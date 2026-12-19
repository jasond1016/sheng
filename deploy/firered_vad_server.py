#!/usr/bin/env python3
"""Standalone zero-framework HTTP + WebSocket FireRedVAD service (CPU-only, ~2.3 MB ONNX).

Exposes:
  - GET  /health
  - GET  /ws/vad        (RFC 6455 WebSocket streaming VAD used by Sheng Live)
  - POST /v1/vad/detect (multipart WAV batch speech timestamp detection)
"""

from __future__ import annotations

import argparse
import email.parser
import email.policy
import io
import json
import logging
import os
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
    TARGET_SAMPLE_RATE,
    FireRedVADManager,
    handle_vad_websocket,
    is_websocket_upgrade,
    maybe_create_vad,
)

MAX_BODY_BYTES = 32 * 1024 * 1024

logging.basicConfig(
    level=logging.INFO,
    format="%(asctime)s [%(levelname)s] %(message)s",
)
logger = logging.getLogger("firered-vad-server")


def decode_audio_to_16k_mono(data: bytes) -> np.ndarray:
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


def make_handler(vad_manager: FireRedVADManager, model_spec: str) -> type[BaseHTTPRequestHandler]:
    class FireRedVADHTTPHandler(BaseHTTPRequestHandler):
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
                handle_vad_websocket(self, vad_manager)
                return
            if path == "/health":
                self._send_json(HTTPStatus.OK, {
                    "status": "ok",
                    "backend": vad_manager.backend_name,
                    "model": model_spec,
                })
                return
            self._send_json(HTTPStatus.NOT_FOUND, {"detail": f"not found: {path}"})

        def do_POST(self) -> None:  # noqa: N802
            path = urlparse(self.path).path.rstrip("/")
            if path != "/v1/vad/detect":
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

            uploads = form.files.get("file") or form.files.get("files") or []
            if not uploads:
                self._send_json(HTTPStatus.BAD_REQUEST, {"detail": "missing file field"})
                return

            thr_raw = (form.fields.get("threshold") or [""])[0].strip()
            threshold = float(thr_raw) if thr_raw else None

            try:
                wav = decode_audio_to_16k_mono(uploads[0].data)
                timestamps = vad_manager.detect_timestamps(wav, threshold=threshold)
            except Exception as exc:
                logger.exception("VAD detection failed")
                self._send_json(HTTPStatus.INTERNAL_SERVER_ERROR, {"detail": f"vad error: {exc}"})
                return

            duration_s = round(wav.size / float(TARGET_SAMPLE_RATE), 3) if wav.size else 0.0
            speech_ms = int(round(sum(max(0.0, ed - st) for st, ed in timestamps) * 1000.0))
            self._send_json(HTTPStatus.OK, {
                "has_speech": len(timestamps) > 0,
                "duration_s": duration_s,
                "speech_ms": speech_ms,
                "timestamps": [[st, ed] for st, ed in timestamps],
            })

    return FireRedVADHTTPHandler


def parse_args() -> argparse.Namespace:
    parser = argparse.ArgumentParser(description="Standalone FireRedVAD HTTP + WebSocket server")
    parser.add_argument("--host", default="127.0.0.1", help="Bind host (use 0.0.0.0 for LAN sharing)")
    parser.add_argument("--port", type=int, default=50001, help="Listen port (default: 50001)")
    parser.add_argument("--model", default=DEFAULT_VAD_ONNX_REPO, help="HF repo id or local FireRedVAD dir")
    parser.add_argument("--backend", default="auto", choices=["auto", "onnx", "torch"], help="VAD runtime backend")
    parser.add_argument("--threshold", type=float, default=0.40, help="Speech probability threshold (default: 0.40)")
    return parser.parse_args()


def main() -> None:
    args = parse_args()
    vad_manager = maybe_create_vad(
        mode="firered",
        model_spec=args.model,
        backend=args.backend,
        threshold=args.threshold,
    )
    assert vad_manager is not None
    server = ThreadingHTTPServer((args.host, args.port), make_handler(vad_manager, args.model))
    logger.info(
        "Listening on http://%s:%d (endpoints: /health, /ws/vad, /v1/vad/detect | backend=%s)",
        args.host,
        args.port,
        vad_manager.backend_name,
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
