#!/usr/bin/env python3
"""Zero-framework FastAPI-free HTTP ASR server for iic/SenseVoiceSmall.

Uses Python standard library ThreadingHTTPServer + email.parser so it runs directly
inside any existing PyTorch+FunASR environment (no fastapi/uvicorn required).

Exposes:
  - GET  /health
  - POST /api/v1/asr              (FunAudioLLM SenseVoice multipart format)
  - POST /v1/audio/transcriptions (OpenAI-compatible audio transcription format)
"""

from __future__ import annotations

import argparse
import email.parser
import email.policy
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
from funasr import AutoModel

from firered_vad import (
    DEFAULT_VAD_ONNX_REPO,
    FireRedVADManager,
    handle_vad_websocket,
    is_websocket_upgrade,
    maybe_create_vad,
    smart_join_transcripts,
)

try:
    from funasr.utils.postprocess_utils import rich_transcription_postprocess
except ImportError:  # pragma: no cover - fallback for older funasr versions
    rich_transcription_postprocess = None  # type: ignore[assignment]

TARGET_SAMPLE_RATE = 16000
VALID_LANGS = {"auto", "zh", "en", "yue", "ja", "ko", "nospeech"}
TAG_RE = re.compile(r"<\|[^|>]*\|>")
MAX_BODY_BYTES = 32 * 1024 * 1024

logging.basicConfig(
    level=logging.INFO,
    format="%(asctime)s [%(levelname)s] %(message)s",
)
logger = logging.getLogger("sensevoice-server")


def normalize_lang(raw: Optional[str]) -> str:
    if not raw:
        return "auto"
    low = raw.strip().lower()
    if low in VALID_LANGS:
        return low
    base = re.split(r"[-_]", low, maxsplit=1)[0]
    if base in {"zh", "cmn", "chinese"}:
        return "zh"
    if base in {"yue", "cantonese"}:
        return "yue"
    if base in {"en", "english"}:
        return "en"
    if base in {"ja", "japanese"}:
        return "ja"
    if base in {"ko", "korean"}:
        return "ko"
    return "auto"


def strip_tags(text: str) -> str:
    if rich_transcription_postprocess is not None:
        try:
            return rich_transcription_postprocess(text).strip()
        except Exception:
            pass
    return TAG_RE.sub("", text).strip()


def decode_audio_to_16k_mono(data: bytes) -> np.ndarray:
    """Decode WAV (fast stdlib path) or general audio bytes into float32 16 kHz mono [-1, 1]."""
    if not data:
        return np.zeros((0,), dtype=np.float32)

    samples: Optional[np.ndarray] = None
    sample_rate = TARGET_SAMPLE_RATE

    # Fast pure-stdlib path for 16-bit PCM WAV uploaded by Live Transcribe.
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


class SenseVoiceEngine:
    def __init__(
        self,
        model_id: str,
        device: str,
        hub: str,
        enable_fsmn_vad: bool,
        vad_manager: Optional[FireRedVADManager] = None,
    ) -> None:
        if device == "auto":
            device = "cuda:0" if torch.cuda.is_available() else "cpu"
        self.model_id = model_id
        self.device = device
        self.hub = hub
        self.enable_fsmn_vad = enable_fsmn_vad
        self.vad_manager = vad_manager
        self._lock = threading.Lock()

        kwargs: dict[str, Any] = {
            "model": model_id,
            "device": device,
            "trust_remote_code": False,
            "disable_update": True,
        }
        if not os.path.isdir(model_id):
            kwargs["hub"] = hub
        if enable_fsmn_vad:
            kwargs["vad_model"] = "fsmn-vad"
            kwargs["vad_kwargs"] = {"max_single_segment_time": 30000}

        logger.info(
            "Loading SenseVoice model=%s device=%s hub=%s fsmn_vad=%s firered_vad=%s ...",
            model_id,
            device,
            hub,
            enable_fsmn_vad,
            vad_manager.backend_name if vad_manager else "disabled",
        )
        self.model = AutoModel(**kwargs)
        logger.info("SenseVoice model ready on %s", device)

    def _generate_one(self, wav: np.ndarray, norm_lang: str) -> str:
        res = self.model.generate(
            input=wav,
            cache={},
            language=norm_lang,
            use_itn=True,
            batch_size_s=60,
            disable_pbar=True,
        )
        if isinstance(res, list) and res:
            first = res[0]
            if isinstance(first, dict):
                return str(first.get("text") or "")
            return str(first)
        return ""

    def infer_batch(self, audio_arrays: List[np.ndarray], lang: str) -> List[str]:
        norm_lang = normalize_lang(lang)
        outputs: List[str] = []
        for wav in audio_arrays:
            if wav.size == 0 or float(np.max(np.abs(wav))) < 1e-6:
                outputs.append("")
                continue

            if self.vad_manager is not None:
                chunks = self.vad_manager.detect_and_extract(wav)
                if not chunks:
                    outputs.append("")
                    continue
            else:
                chunks = [wav]

            if len(chunks) == 1:
                with self._lock:
                    outputs.append(self._generate_one(chunks[0], norm_lang))
                continue

            raw_parts: List[str] = []
            with self._lock:
                for ch in chunks:
                    raw_parts.append(self._generate_one(ch, norm_lang))

            # Preserve leading SenseVoice control tags from first non-empty output while joining clean texts cleanly.
            lead_tags = ""
            clean_parts: List[str] = []
            for raw in raw_parts:
                if not lead_tags and raw:
                    m = re.match(r"^(?:<\|[^|>]*\|>)+", raw.strip())
                    if m:
                        lead_tags = m.group(0)
                clean = strip_tags(raw)
                if clean:
                    clean_parts.append(clean)
            joined_clean = smart_join_transcripts(clean_parts)
            outputs.append(f"{lead_tags}{joined_clean}" if joined_clean else "")
        return outputs


def make_handler(engine: SenseVoiceEngine) -> type[BaseHTTPRequestHandler]:
    class SenseVoiceHTTPHandler(BaseHTTPRequestHandler):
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
            if path == "/health":
                vad_mgr = getattr(engine, "vad_manager", None)
                self._send_json(HTTPStatus.OK, {
                    "status": "ok",
                    "model": engine.model_id,
                    "device": engine.device,
                    "hub": engine.hub,
                    "vad": {
                        "enabled": vad_mgr is not None or getattr(engine, "enable_fsmn_vad", False),
                        "backend": getattr(vad_mgr, "backend_name", "fsmn-vad" if getattr(engine, "enable_fsmn_vad", False) else None),
                    },
                })
                return
            self._send_json(HTTPStatus.NOT_FOUND, {"detail": f"not found: {path}"})

        def do_POST(self) -> None:  # noqa: N802
            path = urlparse(self.path).path.rstrip("/")
            if path not in {"/api/v1/asr", "/v1/audio/transcriptions"}:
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

            if path == "/api/v1/asr":
                self._handle_sensevoice(form)
            else:
                self._handle_openai_transcriptions(form)

        def _handle_sensevoice(self, form: MultipartForm) -> None:
            uploads = form.files.get("files") or form.files.get("file") or []
            if not uploads:
                self._send_json(HTTPStatus.BAD_REQUEST, {"detail": "missing files field"})
                return

            keys_raw = (form.fields.get("keys") or [""])[0]
            key_list = [k.strip() for k in keys_raw.split(",") if k.strip()] if keys_raw else []
            lang = (form.fields.get("lang") or ["auto"])[0]

            arrays: List[np.ndarray] = []
            parsed_keys: List[str] = []
            for idx, upload in enumerate(uploads):
                try:
                    wav = decode_audio_to_16k_mono(upload.data)
                except Exception as exc:
                    self._send_json(HTTPStatus.BAD_REQUEST, {"detail": f"invalid audio file #{idx}: {exc}"})
                    return
                arrays.append(wav)
                if idx < len(key_list):
                    parsed_keys.append(key_list[idx])
                elif upload.filename:
                    parsed_keys.append(upload.filename)
                else:
                    parsed_keys.append(f"audio-{idx}")

            try:
                raw_outputs = engine.infer_batch(arrays, lang)
            except Exception as exc:
                logger.exception("Inference failed")
                self._send_json(HTTPStatus.INTERNAL_SERVER_ERROR, {"detail": f"inference error: {exc}"})
                return

            results = []
            for k, raw in zip(parsed_keys, raw_outputs):
                clean = strip_tags(raw)
                results.append({
                    "key": k,
                    "raw_text": raw,
                    "clean_text": clean,
                    "text": clean,
                })
            self._send_json(HTTPStatus.OK, {"result": results})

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
                raw_outputs = engine.infer_batch([wav], lang)
            except Exception as exc:
                logger.exception("Inference failed")
                self._send_json(HTTPStatus.INTERNAL_SERVER_ERROR, {"detail": f"inference error: {exc}"})
                return

            raw = raw_outputs[0] if raw_outputs else ""
            self._send_json(HTTPStatus.OK, {
                "text": raw,
                "clean_text": strip_tags(raw),
            })

    return SenseVoiceHTTPHandler


def parse_args() -> argparse.Namespace:
    parser = argparse.ArgumentParser(description="SenseVoiceSmall HTTP server for Live Transcribe")
    parser.add_argument("--host", default="127.0.0.1", help="Bind host (use 0.0.0.0 for LAN sharing)")
    parser.add_argument("--port", type=int, default=50000, help="Listen port (default: 50000)")
    parser.add_argument("--model", default="iic/SenseVoiceSmall", help="ModelScope/HuggingFace model ID or local dir")
    parser.add_argument("--device", default="auto", help="Inference device: auto, cuda:0, cpu")
    parser.add_argument("--hub", default="ms", choices=["ms", "hf"], help="Model hub: ms (ModelScope) or hf (HuggingFace)")
    parser.add_argument(
        "--vad",
        nargs="?",
        const="fsmn",
        default="auto",
        choices=["auto", "firered", "fsmn", "none"],
        help="VAD mode: auto (FireRedVAD if available), firered, fsmn (bare --vad), or none",
    )
    parser.add_argument("--vad-model", default=DEFAULT_VAD_ONNX_REPO, help="FireRedVAD HF repo or local model dir")
    parser.add_argument("--vad-backend", default="auto", choices=["auto", "onnx", "torch"], help="FireRedVAD runtime backend")
    parser.add_argument("--vad-threshold", type=float, default=0.40, help="FireRedVAD speech threshold (default: 0.40)")
    return parser.parse_args()


def main() -> None:
    args = parse_args()
    enable_fsmn = args.vad == "fsmn"
    vad_manager = None
    if args.vad in ("auto", "firered"):
        vad_manager = maybe_create_vad(
            mode=args.vad,
            model_spec=args.vad_model,
            backend=args.vad_backend,
            threshold=args.vad_threshold,
        )
    engine = SenseVoiceEngine(
        model_id=args.model,
        device=args.device,
        hub=args.hub,
        enable_fsmn_vad=enable_fsmn,
        vad_manager=vad_manager,
    )
    server = ThreadingHTTPServer((args.host, args.port), make_handler(engine))
    logger.info(
        "Listening on http://%s:%d (endpoints: /health, /ws/vad, /api/v1/asr, /v1/audio/transcriptions | vad=%s)",
        args.host,
        args.port,
        vad_manager.backend_name if vad_manager else ("fsmn-vad" if enable_fsmn else "disabled"),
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
