#!/usr/bin/env python3
"""Zero-framework HTTP + FireRedVAD server for Cohere Transcribe 2 (2B / Nano 450M).

Uses Python standard library ThreadingHTTPServer + email.parser so it runs directly
without FastAPI/Uvicorn.

Exposes:
  - GET  /health
  - GET  /v1/models
  - GET  /ws/vad                 (streaming FireRedVAD WebSocket)
  - POST /v1/audio/transcriptions (OpenAI-compatible multipart endpoint + transcript_mode)
  - POST /api/v1/asr              (FunASR-compatible multipart alias)
"""

from __future__ import annotations

import argparse
import email.parser
import email.policy
import importlib.util
import inspect
import io
import json
import logging
import os
import re
import signal
import threading
import wave
from dataclasses import dataclass
from http import HTTPStatus
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any, Dict, List, Optional
from urllib.parse import urlparse

import numpy as np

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

COHERE_SUPPORTED_LANGUAGES = {
    "en", "fr", "de", "it", "es", "pt", "el", "nl", "pl", "zh", "ja", "ko", "vi", "ar",
}

HINT_TO_COHERE_LANG = {
    "zh": "zh",
    "zh-cn": "zh",
    "zh-hans": "zh",
    "zh-tw": "zh",
    "cmn": "zh",
    "chinese": "zh",
    "mandarin": "zh",
    "en": "en",
    "en-us": "en",
    "en-gb": "en",
    "english": "en",
    "ja": "ja",
    "japanese": "ja",
    "ko": "ko",
    "korean": "ko",
    "fr": "fr",
    "french": "fr",
    "de": "de",
    "german": "de",
    "es": "es",
    "spanish": "es",
    "it": "it",
    "italian": "it",
    "pt": "pt",
    "portuguese": "pt",
    "el": "el",
    "greek": "el",
    "nl": "nl",
    "dutch": "nl",
    "pl": "pl",
    "polish": "pl",
    "vi": "vi",
    "vietnamese": "vi",
    "ar": "ar",
    "arabic": "ar",
}

SPECIAL_TAG_RE = re.compile(r"<\|([^|>]+)\|>")

logging.basicConfig(
    level=logging.INFO,
    format="%(asctime)s [%(levelname)s] %(message)s",
)
logger = logging.getLogger("cohere-asr-server")


def hint_to_cohere_language(raw: Optional[str]) -> Optional[str]:
    if not raw:
        return None
    low = raw.strip().lower()
    if not low or low == "auto":
        return None
    if low in HINT_TO_COHERE_LANG:
        return HINT_TO_COHERE_LANG[low]
    base = re.split(r"[-_]", low, maxsplit=1)[0]
    mapped = HINT_TO_COHERE_LANG.get(base, base)
    return mapped if mapped in COHERE_SUPPORTED_LANGUAGES else None


def normalize_transcript_mode(raw: Optional[str], default: str = "clean") -> str:
    low = (raw or "").strip().lower()
    if low in {"clean", "verbatim"}:
        return low
    dlow = (default or "clean").strip().lower()
    return dlow if dlow in {"clean", "verbatim"} else "clean"


def extract_cohere_language(raw_with_specials: str) -> str:
    """Extract the 2-letter ISO language code from decoded Cohere special tokens."""
    if not raw_with_specials:
        return ""
    for match in SPECIAL_TAG_RE.finditer(raw_with_specials):
        tok = match.group(1).strip().lower()
        if tok in COHERE_SUPPORTED_LANGUAGES:
            return tok
    return ""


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
        import soundfile as sf  # lazy import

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


def resolve_dtype(name: str, device: str, torch_mod: Any) -> Any:
    low = name.strip().lower()
    if low in {"float32", "fp32"} or device == "cpu":
        return torch_mod.float32
    if low in {"float16", "fp16"}:
        return torch_mod.float16
    return torch_mod.bfloat16


class CohereASREngine:
    def __init__(
        self,
        model_id: str,
        device: str,
        dtype_name: str,
        max_new_tokens: int = 512,
        default_transcript_mode: str = "clean",
        vad_manager: Optional[FireRedVADManager] = None,
    ) -> None:
        import torch
        from transformers import AutoModelForSpeechSeq2Seq, AutoProcessor

        if device == "auto":
            device = "cuda:0" if torch.cuda.is_available() else "cpu"

        self._torch = torch
        self.model_id = model_id
        self.device = device
        self.dtype = resolve_dtype(dtype_name, device, torch)
        self.max_new_tokens = max(64, int(max_new_tokens))
        self.default_transcript_mode = normalize_transcript_mode(default_transcript_mode)
        self.vad_manager = vad_manager
        self._lock = threading.Lock()

        local_only = os.path.isdir(model_id)
        logger.info(
            "Loading Cohere Transcribe 2 model=%s device=%s dtype=%s mode=%s ...",
            model_id,
            device,
            self.dtype,
            self.default_transcript_mode,
        )
        self.processor = AutoProcessor.from_pretrained(model_id, local_files_only=local_only)
        has_triton = importlib.util.find_spec("triton") is not None
        load_kwargs: Dict[str, Any] = {
            "device_map": device,
            "local_files_only": local_only,
        }
        if not has_triton:
            # transformers>=5.27 may enable liger-kernels by default, which requires Triton
            # (typically unavailable on native Windows). Disable hub kernels cleanly when absent.
            load_kwargs["use_kernels"] = False
        try:
            self.model = AutoModelForSpeechSeq2Seq.from_pretrained(
                model_id,
                dtype=self.dtype,
                **load_kwargs,
            )
        except TypeError:
            load_kwargs.pop("use_kernels", None)
            try:
                self.model = AutoModelForSpeechSeq2Seq.from_pretrained(
                    model_id,
                    dtype=self.dtype,
                    **load_kwargs,
                )
            except TypeError:
                self.model = AutoModelForSpeechSeq2Seq.from_pretrained(
                    model_id,
                    torch_dtype=self.dtype,
                    **load_kwargs,
                )
        self.model.eval()
        logger.info("Cohere Transcribe 2 ready on %s (%s)", device, self.dtype)

    def _move_inputs(self, inputs: Any) -> Dict[str, Any]:
        torch = self._torch
        if hasattr(inputs, "to"):
            try:
                moved = inputs.to(self.device, dtype=self.dtype)
                return dict(moved)
            except Exception:
                pass
        out: Dict[str, Any] = {}
        for k, v in dict(inputs).items():
            if hasattr(v, "to"):
                if hasattr(v, "is_floating_point") and v.is_floating_point():
                    out[k] = v.to(device=self.device, dtype=self.dtype)
                else:
                    out[k] = v.to(device=self.device)
            elif isinstance(v, torch.Tensor):
                out[k] = v
            else:
                out[k] = v
        return out

    def _transcribe_chunk(self, wav: np.ndarray, cohere_lang: Optional[str], transcript_mode: str) -> tuple[str, str]:
        req_params = inspect.signature(self.processor.apply_transcription_request).parameters
        req_has_var_kw = any(p.kind == inspect.Parameter.VAR_KEYWORD for p in req_params.values())
        req_kwargs: Dict[str, Any] = {
            "audio": wav,
            "language": cohere_lang,
        }
        if "sampling_rate" in req_params:
            req_kwargs["sampling_rate"] = TARGET_SAMPLE_RATE
        if "transcript_mode" in req_params or req_has_var_kw:
            req_kwargs["transcript_mode"] = transcript_mode

        try:
            raw_inputs = self.processor.apply_transcription_request(**req_kwargs)
        except TypeError:
            req_kwargs.pop("transcript_mode", None)
            raw_inputs = self.processor.apply_transcription_request(**req_kwargs)
        chunk_index = raw_inputs.get("audio_chunk_index") if hasattr(raw_inputs, "get") else None
        gen_inputs = self._move_inputs(raw_inputs)

        with self._lock:
            with self._torch.inference_mode():
                outputs = self.model.generate(**gen_inputs, max_new_tokens=self.max_new_tokens)

        dec_params = inspect.signature(self.processor.decode).parameters
        dec_has_var_kw = any(p.kind == inspect.Parameter.VAR_KEYWORD for p in dec_params.values())
        dec_kwargs: Dict[str, Any] = {"skip_special_tokens": True}
        if chunk_index is not None and ("audio_chunk_index" in dec_params or dec_has_var_kw):
            dec_kwargs["audio_chunk_index"] = chunk_index

        try:
            decoded = self.processor.decode(outputs, **dec_kwargs)
        except TypeError:
            dec_kwargs.pop("audio_chunk_index", None)
            decoded = self.processor.decode(outputs, **dec_kwargs)
        if isinstance(decoded, (list, tuple)):
            text = str(decoded[0] if decoded else "").strip()
        else:
            text = str(decoded or "").strip()

        iso_lang = cohere_lang or ""
        if not iso_lang:
            try:
                raw_dec_kwargs = dict(dec_kwargs)
                raw_dec_kwargs["skip_special_tokens"] = False
                raw_decoded = self.processor.decode(outputs, **raw_dec_kwargs)
                raw_str = str(raw_decoded[0] if isinstance(raw_decoded, (list, tuple)) and raw_decoded else raw_decoded)
                iso_lang = extract_cohere_language(raw_str)
            except Exception:
                iso_lang = ""
        return text, iso_lang

    def infer_one(
        self,
        wav: np.ndarray,
        lang_hint: Optional[str],
        transcript_mode: Optional[str] = None,
    ) -> tuple[str, str]:
        cohere_lang = hint_to_cohere_language(lang_hint)
        if wav.size == 0 or float(np.max(np.abs(wav))) < 1e-6:
            return "", cohere_lang or ""

        mode = normalize_transcript_mode(transcript_mode, self.default_transcript_mode)
        if self.vad_manager is not None:
            chunks = self.vad_manager.detect_and_extract(wav)
            if not chunks:
                return "", cohere_lang or ""
        else:
            chunks = [wav]

        texts: List[str] = []
        detected_lang = cohere_lang or ""
        for chunk in chunks:
            txt, lang_out = self._transcribe_chunk(chunk, cohere_lang, mode)
            if txt:
                texts.append(txt)
            if not detected_lang and lang_out:
                detected_lang = lang_out
        return smart_join_transcripts(texts), detected_lang


def make_handler(engine: Any) -> type[BaseHTTPRequestHandler]:
    class CohereASRHTTPHandler(BaseHTTPRequestHandler):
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
            if path == "/v1/models":
                self._send_json(HTTPStatus.OK, {
                    "object": "list",
                    "data": [{
                        "id": engine.model_id,
                        "object": "model",
                        "owned_by": "cohere",
                    }],
                })
                return
            if path == "/health":
                vad_mgr = getattr(engine, "vad_manager", None)
                self._send_json(HTTPStatus.OK, {
                    "status": "ok",
                    "model": engine.model_id,
                    "device": str(engine.device),
                    "dtype": str(engine.dtype),
                    "transcript_mode": getattr(engine, "default_transcript_mode", "clean"),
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
            mode = (form.fields.get("transcript_mode") or [""])[0]
            try:
                wav = decode_audio_to_16k_mono(uploads[0].data)
            except Exception as exc:
                self._send_json(HTTPStatus.BAD_REQUEST, {"detail": f"invalid audio file: {exc}"})
                return

            try:
                text, iso_lang = engine.infer_one(wav, lang, transcript_mode=mode)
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
            mode = (form.fields.get("transcript_mode") or [""])[0]

            results = []
            for idx, upload in enumerate(uploads):
                try:
                    wav = decode_audio_to_16k_mono(upload.data)
                    text, iso_lang = engine.infer_one(wav, lang, transcript_mode=mode)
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

    return CohereASRHTTPHandler


def parse_args() -> argparse.Namespace:
    parser = argparse.ArgumentParser(description="Cohere Transcribe 2 HTTP + FireRedVAD server")
    parser.add_argument("--host", default="127.0.0.1", help="Bind host (use 0.0.0.0 for LAN sharing)")
    parser.add_argument("--port", type=int, default=8001, help="Listen port (default: 8001)")
    parser.add_argument("--model", default="CohereLabs/cohere-transcribe-2.0", help="HF repo id or local snapshot directory")
    parser.add_argument("--device", default="auto", help="Inference device: auto, cuda:0, cpu")
    parser.add_argument("--dtype", default="bfloat16", choices=["bfloat16", "float16", "float32"], help="Tensor precision")
    parser.add_argument("--max-new-tokens", type=int, default=512, help="Max decode tokens per utterance")
    parser.add_argument("--transcript-mode", default="clean", choices=["clean", "verbatim"], help="Default transcript mode")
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
    engine = CohereASREngine(
        model_id=args.model,
        device=args.device,
        dtype_name=args.dtype,
        max_new_tokens=args.max_new_tokens,
        default_transcript_mode=args.transcript_mode,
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
