#!/usr/bin/env python3
"""Zero-framework HTTP server for Qwen3-ASR (1.7B / 0.6B) on Windows/Linux CUDA.

Uses Python standard library ThreadingHTTPServer + email.parser so it runs directly
inside any existing PyTorch+qwen-asr environment without FastAPI/Uvicorn.

Exposes:
  - GET  /health
  - POST /v1/audio/transcriptions (OpenAI-compatible format used by Live Transcribe Qwen3-ASR preset)
  - POST /api/v1/asr              (FunASR-compatible multipart alias)
"""

from __future__ import annotations

import argparse
import email.parser
import email.policy
import importlib.util
import io
import json
import logging
import os
import re
import signal
import sys
import threading
import wave
from dataclasses import dataclass
from http import HTTPStatus
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any, Dict, List, Optional
from urllib.parse import urlparse

import numpy as np
import soundfile as sf
import torch
from qwen_asr import Qwen3ASRModel

from firered_vad import (
    DEFAULT_VAD_ONNX_REPO,
    FireRedVADManager,
    handle_vad_websocket,
    is_websocket_upgrade,
    maybe_create_vad,
    smart_join_transcripts,
)

TARGET_SAMPLE_RATE = 16000
MAX_BODY_BYTES = 32 * 1024 * 1024

HINT_TO_QWEN_LANG = {
    "zh": "Chinese",
    "zh-cn": "Chinese",
    "zh-hans": "Chinese",
    "zh-tw": "Chinese",
    "cmn": "Chinese",
    "chinese": "Chinese",
    "yue": "Cantonese",
    "cantonese": "Cantonese",
    "en": "English",
    "en-us": "English",
    "en-gb": "English",
    "english": "English",
    "ja": "Japanese",
    "japanese": "Japanese",
    "ko": "Korean",
    "korean": "Korean",
    "fr": "French",
    "french": "French",
    "de": "German",
    "german": "German",
    "es": "Spanish",
    "spanish": "Spanish",
}

QWEN_TO_ISO_LANG = {
    "chinese": "zh",
    "mandarin": "zh",
    "cantonese": "yue",
    "english": "en",
    "japanese": "ja",
    "korean": "ko",
    "french": "fr",
    "german": "de",
    "spanish": "es",
}

logging.basicConfig(
    level=logging.INFO,
    format="%(asctime)s [%(levelname)s] %(message)s",
)
logger = logging.getLogger("qwen3-asr-server")


def hint_to_qwen_language(raw: Optional[str]) -> Optional[str]:
    if not raw:
        return None
    low = raw.strip().lower()
    if not low or low == "auto":
        return None
    if low in HINT_TO_QWEN_LANG:
        return HINT_TO_QWEN_LANG[low]
    base = re.split(r"[-_]", low, maxsplit=1)[0]
    return HINT_TO_QWEN_LANG.get(base)


def qwen_language_to_iso(raw: Optional[str]) -> str:
    if not raw:
        return ""
    first = raw.split(",")[0].strip().lower()
    if not first or first in {"none", "unknown"}:
        return ""
    return QWEN_TO_ISO_LANG.get(first, first)


def decode_audio_to_16k_mono(data: bytes) -> np.ndarray:
    """Decode WAV (fast stdlib path) or general audio bytes into float32 16 kHz mono [-1, 1]."""
    if not data:
        return np.zeros((0,), dtype=np.float32)

    samples: Optional[np.ndarray] = None
    sample_rate = TARGET_SAMPLE_RATE

    try:
        with wave.open(io.BytesIO(data), "rb") as wf:
            if wf.getsampwidth() == 2:
                sample_rate = wf.getframerate()
                channels = max(1, wf.getnchannels())
                frames = wf.readframes(wf.getnframes())
                pcm = np.frombuffer(frames, dtype=np.int16).astype(np.float32) / 32768.0
                if channels > 1:
                    pcm = pcm.reshape(-1, channels).mean(axis=1)
                samples = pcm
    except Exception:
        samples = None

    if samples is None:
        arr, sample_rate = sf.read(io.BytesIO(data), dtype="float32", always_2d=True)
        samples = arr.mean(axis=1) if arr.shape[1] > 1 else arr[:, 0]

    if samples.size == 0:
        return samples.astype(np.float32)

    if sample_rate != TARGET_SAMPLE_RATE and sample_rate > 0:
        duration_sec = samples.shape[0] / float(sample_rate)
        target_len = max(1, int(round(duration_sec * TARGET_SAMPLE_RATE)))
        src_idx = np.linspace(0.0, float(samples.shape[0] - 1), num=samples.shape[0], dtype=np.float64)
        dst_idx = np.linspace(0.0, float(samples.shape[0] - 1), num=target_len, dtype=np.float64)
        samples = np.interp(dst_idx, src_idx, samples).astype(np.float32)

    return np.ascontiguousarray(samples, dtype=np.float32)


@dataclass
class MultipartFile:
    filename: str
    data: bytes


@dataclass
class MultipartForm:
    fields: Dict[str, List[str]]
    files: Dict[str, List[MultipartFile]]


def parse_multipart(content_type: str, body: bytes) -> MultipartForm:
    header = f"Content-Type: {content_type}\r\nMIME-Version: 1.0\r\n\r\n".encode("latin-1")
    msg = email.parser.BytesParser(policy=email.policy.default).parsebytes(header + body)
    if not msg.is_multipart():
        raise ValueError("request body is not multipart/form-data")

    fields: Dict[str, List[str]] = {}
    files: Dict[str, List[MultipartFile]] = {}
    for part in msg.iter_parts():
        name = part.get_param("name", header="content-disposition")
        if not name:
            continue
        payload = part.get_payload(decode=True) or b""
        filename = part.get_filename()
        if filename is not None:
            files.setdefault(name, []).append(MultipartFile(filename=filename, data=payload))
        else:
            charset = part.get_content_charset() or "utf-8"
            fields.setdefault(name, []).append(payload.decode(charset, errors="replace"))
    return MultipartForm(fields=fields, files=files)


def resolve_dtype(name: str, device: str) -> torch.dtype:
    low = name.strip().lower()
    if low in {"float32", "fp32"} or device == "cpu":
        return torch.float32
    if low in {"float16", "fp16"}:
        return torch.float16
    return torch.bfloat16


def resolve_backend(requested: str) -> str:
    low = requested.strip().lower()
    if low in {"vllm", "transformers"}:
        return low
    if sys.platform != "win32" and importlib.util.find_spec("vllm") is not None:
        return "vllm"
    return "transformers"


class QwenASREngine:
    def __init__(
        self,
        model_id: str,
        device: str,
        dtype_name: str,
        max_new_tokens: int,
        backend_name: str = "auto",
        gpu_memory_utilization: float = 0.55,
        max_model_len: int = 8192,
        vad_manager: Optional[FireRedVADManager] = None,
    ) -> None:
        if device == "auto":
            device = "cuda:0" if torch.cuda.is_available() else "cpu"
        self.model_id = model_id
        self.device = device
        self.dtype = resolve_dtype(dtype_name, device)
        self.backend = resolve_backend(backend_name)
        self.vad_manager = vad_manager
        self._lock = threading.Lock()

        if self.backend == "vllm":
            logger.info(
                "Loading Qwen3-ASR via vLLM model=%s gpu_mem=%.2f max_model_len=%d ...",
                model_id,
                gpu_memory_utilization,
                max_model_len,
            )
            self.model = Qwen3ASRModel.LLM(
                model=model_id,
                gpu_memory_utilization=gpu_memory_utilization,
                max_model_len=max_model_len,
                max_new_tokens=max_new_tokens,
            )
            logger.info("Qwen3-ASR vLLM ready")
            return

        kwargs: Dict[str, Any] = {
            "dtype": self.dtype,
            "device_map": device,
            "max_inference_batch_size": 8,
            "max_new_tokens": max_new_tokens,
        }
        if os.path.isdir(model_id):
            kwargs["local_files_only"] = True

        logger.info(
            "Loading Qwen3-ASR via transformers model=%s device=%s dtype=%s ...",
            model_id,
            device,
            self.dtype,
        )
        self.model = Qwen3ASRModel.from_pretrained(model_id, **kwargs)
        logger.info("Qwen3-ASR ready on %s (%s)", device, self.dtype)

    def infer_one(self, wav: np.ndarray, lang_hint: Optional[str]) -> tuple[str, str]:
        qwen_lang = hint_to_qwen_language(lang_hint)
        if wav.size == 0 or float(np.max(np.abs(wav))) < 1e-6:
            return "", qwen_language_to_iso(qwen_lang)

        if self.vad_manager is not None:
            chunks = self.vad_manager.detect_and_extract(wav)
            if not chunks:
                return "", qwen_language_to_iso(qwen_lang)
        else:
            chunks = [wav]

        texts: List[str] = []
        iso_lang = qwen_language_to_iso(qwen_lang)
        for chunk in chunks:
            with self._lock:
                res = self.model.transcribe(
                    audio=(chunk, TARGET_SAMPLE_RATE),
                    language=qwen_lang,
                )
            if not res:
                continue
            first = res[0]
            txt = (first.text or "").strip()
            if txt:
                texts.append(txt)
            if not iso_lang or iso_lang == qwen_language_to_iso(qwen_lang):
                detected = qwen_language_to_iso(first.language or qwen_lang)
                if detected:
                    iso_lang = detected
        return smart_join_transcripts(texts), iso_lang


def make_handler(engine: QwenASREngine) -> type[BaseHTTPRequestHandler]:
    class QwenASRHTTPHandler(BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"

        def log_message(self, format: str, *args: Any) -> None:
            logger.info("%s - %s", self.address_string(), format % args)

        def _send_json(self, status: int, payload: Any) -> None:
            raw = json.dumps(payload, ensure_ascii=False).encode("utf-8")
            self.send_response(status)
            self.send_header("Content-Type", "application/json; charset=utf-8")
            self.send_header("Content-Length", str(len(raw)))
            self.end_headers()
            self.wfile.write(raw)

        def _read_body(self) -> bytes:
            length_str = self.headers.get("Content-Length", "0")
            try:
                length = int(length_str)
            except ValueError as exc:
                raise ValueError("invalid Content-Length") from exc
            if length < 0 or length > MAX_BODY_BYTES:
                raise ValueError(f"request body too large: {length}")
            if length == 0:
                return b""
            return self.rfile.read(length)

        def do_GET(self) -> None:  # noqa: N802
            path = urlparse(self.path).path.rstrip("/") or "/"
            if path == "/ws/vad" and is_websocket_upgrade(self.headers):
                handle_vad_websocket(self, getattr(engine, "vad_manager", None))
                return
            if path in {"/health", "/v1/models"}:
                if path == "/v1/models":
                    self._send_json(HTTPStatus.OK, {
                        "object": "list",
                        "data": [{"id": engine.model_id, "object": "model", "owned_by": "qwen-asr"}],
                    })
                    return
                vad_mgr = getattr(engine, "vad_manager", None)
                self._send_json(HTTPStatus.OK, {
                    "status": "ok",
                    "model": engine.model_id,
                    "backend": engine.backend,
                    "device": engine.device,
                    "dtype": str(engine.dtype),
                    "vad": {
                        "enabled": vad_mgr is not None,
                        "backend": getattr(vad_mgr, "backend_name", None),
                    },
                })
                return
            self._send_json(HTTPStatus.NOT_FOUND, {"detail": f"not found: {path}"})

        def do_POST(self) -> None:  # noqa: N802
            path = urlparse(self.path).path.rstrip("/")
            if path not in {"/v1/audio/transcriptions", "/api/v1/asr"}:
                self._send_json(HTTPStatus.NOT_FOUND, {"detail": f"not found: {path}"})
                return

            content_type = self.headers.get("Content-Type", "")
            if "multipart/form-data" not in content_type.lower():
                self._send_json(HTTPStatus.BAD_REQUEST, {"detail": "expected multipart/form-data"})
                return

            try:
                body = self._read_body()
                form = parse_multipart(content_type, body)
            except Exception as exc:
                self._send_json(HTTPStatus.BAD_REQUEST, {"detail": str(exc)})
                return

            if path == "/v1/audio/transcriptions":
                self._handle_openai_transcriptions(form)
            else:
                self._handle_sensevoice_compat(form)

        def _handle_openai_transcriptions(self, form: MultipartForm) -> None:
            uploads = form.files.get("file") or form.files.get("files") or []
            if not uploads:
                self._send_json(HTTPStatus.BAD_REQUEST, {"detail": "missing file field"})
                return

            lang = (form.fields.get("language") or form.fields.get("lang") or ["auto"])[0]
            try:
                wav = decode_audio_to_16k_mono(uploads[0].data)
            except Exception as exc:
                self._send_json(HTTPStatus.BAD_REQUEST, {"detail": f"invalid audio file: {exc}"})
                return

            try:
                text, iso_lang = engine.infer_one(wav, lang)
            except Exception as exc:
                logger.exception("Inference failed")
                self._send_json(HTTPStatus.INTERNAL_SERVER_ERROR, {"detail": f"inference error: {exc}"})
                return

            self._send_json(HTTPStatus.OK, {
                "text": text,
                "language": iso_lang,
            })

        def _handle_sensevoice_compat(self, form: MultipartForm) -> None:
            uploads = form.files.get("files") or form.files.get("file") or []
            if not uploads:
                self._send_json(HTTPStatus.BAD_REQUEST, {"detail": "missing files field"})
                return

            keys_raw = (form.fields.get("keys") or [""])[0]
            key_list = [k.strip() for k in keys_raw.split(",") if k.strip()] if keys_raw else []
            lang = (form.fields.get("lang") or form.fields.get("language") or ["auto"])[0]

            results = []
            for idx, upload in enumerate(uploads):
                try:
                    wav = decode_audio_to_16k_mono(upload.data)
                    text, iso_lang = engine.infer_one(wav, lang)
                except Exception as exc:
                    logger.exception("Inference failed")
                    self._send_json(HTTPStatus.INTERNAL_SERVER_ERROR, {"detail": f"inference error: {exc}"})
                    return
                key = key_list[idx] if idx < len(key_list) else (upload.filename or f"audio-{idx}")
                results.append({
                    "key": key,
                    "text": text,
                    "language": iso_lang,
                })
            self._send_json(HTTPStatus.OK, {"result": results})

    return QwenASRHTTPHandler


def parse_args() -> argparse.Namespace:
    parser = argparse.ArgumentParser(description="Qwen3-ASR HTTP server for Live Transcribe")
    parser.add_argument("--host", default="127.0.0.1", help="Bind host (use 0.0.0.0 for LAN sharing)")
    parser.add_argument("--port", type=int, default=8000, help="Listen port (default: 8000)")
    parser.add_argument("--model", default="Qwen/Qwen3-ASR-1.7B", help="HF repo id or local snapshot directory")
    parser.add_argument("--device", default="auto", help="Inference device: auto, cuda:0, cpu")
    parser.add_argument("--dtype", default="bfloat16", choices=["bfloat16", "float16", "float32"], help="Tensor precision")
    parser.add_argument("--max-new-tokens", type=int, default=256, help="Max decode tokens per utterance")
    parser.add_argument("--backend", default="auto", choices=["auto", "vllm", "transformers"], help="Inference backend")
    parser.add_argument("--gpu-memory-utilization", type=float, default=0.55, help="vLLM GPU memory utilization")
    parser.add_argument("--max-model-len", type=int, default=8192, help="vLLM max sequence length")
    parser.add_argument("--vad", default="auto", choices=["auto", "firered", "none"], help="Pre-ASR & /ws/vad FireRedVAD mode")
    parser.add_argument("--vad-model", default=DEFAULT_VAD_ONNX_REPO, help="FireRedVAD HF repo or local model dir")
    parser.add_argument("--vad-backend", default="auto", choices=["auto", "onnx", "torch"], help="FireRedVAD runtime backend")
    parser.add_argument("--vad-threshold", type=float, default=0.40, help="FireRedVAD speech threshold (default: 0.40)")
    return parser.parse_args()


def main() -> None:
    args = parse_args()
    vad_manager = maybe_create_vad(
        mode=args.vad,
        model_spec=args.vad_model,
        backend=args.vad_backend,
        threshold=args.vad_threshold,
    )
    engine = QwenASREngine(
        model_id=args.model,
        device=args.device,
        dtype_name=args.dtype,
        max_new_tokens=args.max_new_tokens,
        backend_name=args.backend,
        gpu_memory_utilization=args.gpu_memory_utilization,
        max_model_len=args.max_model_len,
        vad_manager=vad_manager,
    )
    server = ThreadingHTTPServer((args.host, args.port), make_handler(engine))
    logger.info(
        "Listening on http://%s:%d (endpoints: /health, /ws/vad, /v1/audio/transcriptions, /api/v1/asr | vad=%s)",
        args.host,
        args.port,
        vad_manager.backend_name if vad_manager else "disabled",
    )

    def _shutdown(_signum: int, _frame: Any) -> None:
        threading.Thread(target=server.shutdown, daemon=True).start()

    for sig in (signal.SIGINT, signal.SIGTERM):
        try:
            signal.signal(sig, _shutdown)
        except Exception:
            pass

    try:
        server.serve_forever()
    finally:
        server.server_close()


if __name__ == "__main__":
    main()
