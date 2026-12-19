#!/usr/bin/env python3
"""Unit tests for FireRedVAD runtime, RFC 6455 /ws/vad server, and Cohere Transcribe 2 server.

Runs purely with stdlib + numpy (no GPU, PyTorch, transformers, or downloaded weights needed).
"""

from __future__ import annotations

import base64
import hashlib
import io
import json
import os
import socket
import struct
import sys
import tempfile
import threading
import unittest
import urllib.error
import urllib.request
import wave
from http.server import ThreadingHTTPServer
from typing import Any, List, Optional, Tuple

import numpy as np

DEPLOY_DIR = os.path.dirname(os.path.abspath(__file__))
if DEPLOY_DIR not in sys.path:
    sys.path.insert(0, DEPLOY_DIR)

import cohere_asr_server  # noqa: E402
import firered_vad  # noqa: E402


def _make_wav_bytes(samples_i16: np.ndarray, sample_rate: int = 16000) -> bytes:
    buf = io.BytesIO()
    with wave.open(buf, "wb") as wf:
        wf.setnchannels(1)
        wf.setsampwidth(2)
        wf.setframerate(sample_rate)
        wf.writeframes(np.asarray(samples_i16, dtype="<i2").tobytes())
    return buf.getvalue()


def _encode_multipart(fields: dict[str, str], files: list[tuple[str, str, bytes]]) -> tuple[str, bytes]:
    boundary = "----ShengTestBoundary7e23b7b4"
    body = bytearray()
    for k, v in fields.items():
        body.extend(f"--{boundary}\r\n".encode("utf-8"))
        body.extend(f'Content-Disposition: form-data; name="{k}"\r\n\r\n{v}\r\n'.encode("utf-8"))
    for field_name, filename, data in files:
        body.extend(f"--{boundary}\r\n".encode("utf-8"))
        body.extend(
            f'Content-Disposition: form-data; name="{field_name}"; filename="{filename}"\r\n'
            f"Content-Type: audio/wav\r\n\r\n".encode("utf-8")
        )
        body.extend(data)
        body.extend(b"\r\n")
    body.extend(f"--{boundary}--\r\n".encode("utf-8"))
    return f"multipart/form-data; boundary={boundary}", bytes(body)


def _send_client_ws_frame(sock: socket.socket, opcode: int, payload: bytes) -> None:
    mask = b"\x12\x34\x56\x78"
    n = len(payload)
    if n <= 125:
        hdr = struct.pack("!BB", 0x80 | opcode, 0x80 | n)
    elif n <= 65535:
        hdr = struct.pack("!BBH", 0x80 | opcode, 0x80 | 126, n)
    else:
        hdr = struct.pack("!BBQ", 0x80 | opcode, 0x80 | 127, n)
    masked = bytes(b ^ mask[i & 3] for i, b in enumerate(payload))
    sock.sendall(hdr + mask + masked)


def _recv_exact(sock: socket.socket, n: int) -> bytes:
    buf = bytearray()
    while len(buf) < n:
        chunk = sock.recv(n - len(buf))
        if not chunk:
            raise EOFError("unexpected socket EOF")
        buf.extend(chunk)
    return bytes(buf)


def _recv_server_ws_frame(sock: socket.socket) -> tuple[int, bytes]:
    b0, b1 = _recv_exact(sock, 2)
    op = b0 & 0x0F
    plen = b1 & 0x7F
    if plen == 126:
        plen = struct.unpack("!H", _recv_exact(sock, 2))[0]
    elif plen == 127:
        plen = struct.unpack("!Q", _recv_exact(sock, 8))[0]
    payload = _recv_exact(sock, plen) if plen > 0 else b""
    return op, payload


def _ws_handshake(host: str, port: int, path: str) -> tuple[socket.socket, str, bytes, str]:
    sock = socket.create_connection((host, port), timeout=3.0)
    key = base64.b64encode(b"0123456789abcdef").decode("ascii")
    req = (
        f"GET {path} HTTP/1.1\r\n"
        f"Host: {host}:{port}\r\n"
        f"Upgrade: websocket\r\n"
        f"Connection: Upgrade\r\n"
        f"Sec-WebSocket-Key: {key}\r\n"
        f"Sec-WebSocket-Version: 13\r\n\r\n"
    ).encode("ascii")
    sock.sendall(req)
    raw_resp = bytearray()
    while b"\r\n\r\n" not in raw_resp:
        chunk = sock.recv(4096)
        if not chunk:
            break
        raw_resp.extend(chunk)
    sep = raw_resp.find(b"\r\n\r\n")
    head = bytes(raw_resp[:sep]).decode("latin-1")
    rest = bytes(raw_resp[sep + 4:])
    return sock, head, rest, key


class _FakeStreamSession:
    def __init__(self, threshold: float = 0.4) -> None:
        self.threshold = threshold
        self.reset_count = 0

    def reset(self) -> None:
        self.reset_count += 1

    def feed_pcm16(self, pcm16: bytes) -> Tuple[bool, float]:
        arr = np.frombuffer(pcm16, dtype="<i2").astype(np.float32) / 32768.0
        amp = float(np.max(np.abs(arr))) if arr.size else 0.0
        prob = 0.91 if amp >= 0.1 else 0.07
        return (prob >= self.threshold), prob


class _FakeVADManager:
    backend_name = "firered-onnx-mock"

    def __init__(self) -> None:
        self.sessions: List[_FakeStreamSession] = []

    def create_stream_session(
        self,
        threshold: Optional[float] = None,
        min_speech_ms: int = 160,
        min_silence_ms: int = 300,
    ) -> _FakeStreamSession:
        del min_speech_ms, min_silence_ms
        sess = _FakeStreamSession(threshold=0.4 if threshold is None else float(threshold))
        self.sessions.append(sess)
        return sess

    def detect_and_extract(self, wav: np.ndarray) -> List[np.ndarray]:
        if wav.size == 0 or float(np.max(np.abs(wav))) < 0.05:
            return []
        return [wav[: len(wav) // 2], wav[len(wav) // 2 :]]


class TestFireRedVADRuntime(unittest.TestCase):
    def test_load_cmvn_json_and_kaldi_formats(self) -> None:
        dim = 80
        want_mean = np.linspace(-2.0, 2.0, dim, dtype=np.float64)
        want_std = np.linspace(0.5, 2.5, dim, dtype=np.float64)
        want_istd = 1.0 / want_std

        count = 1000.0
        row0 = want_mean * count
        row1 = (want_std ** 2 + want_mean ** 2) * count
        stats = np.zeros((2, dim + 1), dtype=np.float64)
        stats[0, :dim] = row0
        stats[1, :dim] = row1
        stats[0, dim] = count
        stats[1, dim] = count

        with tempfile.TemporaryDirectory() as tmp:
            # 1. JSON cmvn (legacy cmvn_means/cmvn_istd)
            json_path = os.path.join(tmp, "cmvn.json")
            with open(json_path, "w", encoding="utf-8") as fh:
                json.dump({"cmvn_means": want_mean.tolist(), "cmvn_istd": want_istd.tolist()}, fh)
            m, s = firered_vad.load_cmvn(json_path)
            np.testing.assert_allclose(m, want_mean.astype(np.float32), rtol=1e-5, atol=1e-5)
            np.testing.assert_allclose(s, want_istd.astype(np.float32), rtol=1e-5, atol=1e-5)

            # 1b. Real Mazino0/fire-red-streaming-vad-onnx JSON keys (dim, means, inv_stddevs)
            onnx_json_path = os.path.join(tmp, "cmvn_onnx.json")
            with open(onnx_json_path, "w", encoding="utf-8") as fh:
                json.dump({"dim": dim, "means": want_mean.tolist(), "inv_stddevs": want_istd.tolist()}, fh)
            m_o, s_o = firered_vad.load_cmvn(onnx_json_path)
            np.testing.assert_allclose(m_o, want_mean.astype(np.float32), rtol=1e-5, atol=1e-5)
            np.testing.assert_allclose(s_o, want_istd.astype(np.float32), rtol=1e-5, atol=1e-5)

            # 1c. JSON std fallback
            std_json_path = os.path.join(tmp, "cmvn_std.json")
            with open(std_json_path, "w", encoding="utf-8") as fh:
                json.dump({"means": want_mean.tolist(), "std": want_std.tolist()}, fh)
            m_std, s_std = firered_vad.load_cmvn(std_json_path)
            np.testing.assert_allclose(m_std, want_mean.astype(np.float32), rtol=1e-5, atol=1e-5)
            np.testing.assert_allclose(s_std, want_istd.astype(np.float32), rtol=1e-5, atol=1e-5)

            # 1d. JSON var fallback
            var_json_path = os.path.join(tmp, "cmvn_var.json")
            with open(var_json_path, "w", encoding="utf-8") as fh:
                json.dump({"means": want_mean.tolist(), "var": (want_std ** 2).tolist()}, fh)
            m_var, s_var = firered_vad.load_cmvn(var_json_path)
            np.testing.assert_allclose(m_var, want_mean.astype(np.float32), rtol=1e-5, atol=1e-5)
            np.testing.assert_allclose(s_var, want_istd.astype(np.float32), rtol=1e-5, atol=1e-5)

            # 2. Kaldi binary DM (<f8) cmvn.ark with key prefix
            dm_path = os.path.join(tmp, "cmvn_dm.ark")
            with open(dm_path, "wb") as fh:
                fh.write(b"global_cmvn \x00BDM ")
                fh.write(b"\x04" + struct.pack("<i", 2))
                fh.write(b"\x04" + struct.pack("<i", dim + 1))
                fh.write(stats.astype("<f8").tobytes())
            m_dm, s_dm = firered_vad.load_cmvn(dm_path)
            np.testing.assert_allclose(m_dm, want_mean.astype(np.float32), rtol=1e-5, atol=1e-5)
            np.testing.assert_allclose(s_dm, want_istd.astype(np.float32), rtol=1e-5, atol=1e-5)

            # 3. Kaldi binary FM (<f4) cmvn.ark without key prefix
            fm_path = os.path.join(tmp, "cmvn_fm.ark")
            with open(fm_path, "wb") as fh:
                fh.write(b"\x00BFM ")
                fh.write(b"\x04" + struct.pack("<i", 2))
                fh.write(b"\x04" + struct.pack("<i", dim + 1))
                fh.write(stats.astype("<f4").tobytes())
            m_fm, s_fm = firered_vad.load_cmvn(fm_path)
            np.testing.assert_allclose(m_fm, want_mean.astype(np.float32), rtol=1e-4, atol=1e-4)
            np.testing.assert_allclose(s_fm, want_istd.astype(np.float32), rtol=1e-4, atol=1e-4)

            # 4. Kaldi text cmvn.ark
            txt_path = os.path.join(tmp, "cmvn_txt.ark")
            with open(txt_path, "w", encoding="utf-8") as fh:
                fh.write("global_cmvn [ ")
                fh.write(" ".join(f"{x:.8f}" for x in stats[0]) + "\n")
                fh.write(" ".join(f"{x:.8f}" for x in stats[1]) + " ]\n")
            m_tx, s_tx = firered_vad.load_cmvn(txt_path)
            np.testing.assert_allclose(m_tx, want_mean.astype(np.float32), rtol=1e-5, atol=1e-5)
            np.testing.assert_allclose(s_tx, want_istd.astype(np.float32), rtol=1e-5, atol=1e-5)

    def test_probs_to_timestamps_chunks_join_and_hysteresis(self) -> None:
        # 10 ms per frame: short 50ms burst (ignored), gap, 600ms speech, 100ms dip (merged), 500ms speech
        probs = np.zeros(220, dtype=np.float32)
        probs[5:10] = 0.90     # too short (<200ms) -> filtered out
        probs[30:90] = 0.85    # 600ms speech
        probs[100:150] = 0.90  # 100ms gap -> merged with previous
        ts = firered_vad.probs_to_timestamps(
            probs,
            threshold=0.4,
            smooth_window_size=1,
            min_speech_ms=200,
            min_silence_ms=150,
            merge_silence_ms=300,
            max_speech_sec=28.0,
        )
        self.assertEqual(len(ts), 1)
        self.assertAlmostEqual(ts[0][0], 0.30, places=2)
        self.assertAlmostEqual(ts[0][1], 1.50, places=2)

        # Test valley splitting when max_speech_sec is exceeded
        long_probs = np.full(120, 0.90, dtype=np.float32)  # 1.2s
        long_probs[65:70] = 0.45  # dip in second half under 1.0s limit
        split_ts = firered_vad.probs_to_timestamps(
            long_probs,
            threshold=0.4,
            smooth_window_size=1,
            min_speech_ms=100,
            min_silence_ms=100,
            max_speech_sec=1.0,
        )
        self.assertGreaterEqual(len(split_ts), 2)

        wav = np.ones(16000 * 2, dtype=np.float32) * 0.25
        chunks = firered_vad.extract_speech_chunks(wav, [(0.3, 0.6), (0.7, 1.0)], pad_ms=150)
        # 0.6+0.15=0.75 overlaps 0.7-0.15=0.55 -> merged into one chunk
        self.assertEqual(len(chunks), 1)

        self.assertEqual(firered_vad.smart_join_transcripts(["你好，", "世界。"]), "你好，世界。")
        self.assertEqual(firered_vad.smart_join_transcripts(["Hello", "world."]), "Hello world.")

        st = firered_vad.HysteresisState(threshold=0.4, min_speech_ms=40, min_silence_ms=40)
        sp, _ = st.step_probs(np.array([0.8, 0.8], dtype=np.float32))
        self.assertFalse(sp)
        sp, _ = st.step_probs(np.array([0.8, 0.8], dtype=np.float32))
        self.assertTrue(sp)
        sp, _ = st.step_probs(np.array([0.1, 0.1, 0.1, 0.1], dtype=np.float32))
        self.assertFalse(sp)
        st.reset()
        self.assertFalse(st.speaking)

    def test_websocket_vad_server_enabled_and_disabled(self) -> None:
        fake_vad = _FakeVADManager()

        class _DummyEngine:
            model_id = "mock-asr"
            device = "cpu"
            dtype = "float32"
            default_transcript_mode = "clean"
            vad_manager = fake_vad

        # 1. Enabled /ws/vad server
        srv = ThreadingHTTPServer(("127.0.0.1", 0), cohere_asr_server.make_handler(_DummyEngine()))
        th = threading.Thread(target=srv.serve_forever, daemon=True)
        th.start()
        try:
            host, port = srv.server_address
            sock, head, rest, key = _ws_handshake(host, port, "/ws/vad")
            try:
                self.assertIn("101 Switching Protocols", head)
                expected_accept = base64.b64encode(
                    hashlib.sha1((key + firered_vad.WS_GUID).encode("ascii")).digest()
                ).decode("ascii")
                self.assertIn(expected_accept, head)
                self.assertEqual(rest, b"")

                # start -> ready
                _send_client_ws_frame(sock, 0x1, json.dumps({"type": "start", "threshold": 0.45}).encode("utf-8"))
                op, payload = _recv_server_ws_frame(sock)
                self.assertEqual(op, 0x1)
                msg = json.loads(payload.decode("utf-8"))
                self.assertEqual(msg["type"], "ready")
                self.assertEqual(msg["backend"], "firered-onnx-mock")

                # silence binary -> speaking=False
                silent_pcm = np.zeros(640, dtype="<i2").tobytes()
                _send_client_ws_frame(sock, 0x2, silent_pcm)
                op, payload = _recv_server_ws_frame(sock)
                msg = json.loads(payload.decode("utf-8"))
                self.assertEqual(msg["type"], "vad")
                self.assertFalse(msg["speaking"])

                # speech binary -> speaking=True
                loud_pcm = np.full(640, 12000, dtype="<i2").tobytes()
                _send_client_ws_frame(sock, 0x2, loud_pcm)
                op, payload = _recv_server_ws_frame(sock)
                msg = json.loads(payload.decode("utf-8"))
                self.assertEqual(msg["type"], "vad")
                self.assertTrue(msg["speaking"])
                self.assertGreater(msg["prob"], 0.8)

                # ping -> pong
                _send_client_ws_frame(sock, 0x9, b"ping-1")
                op, payload = _recv_server_ws_frame(sock)
                self.assertEqual(op, 0xA)
                self.assertEqual(payload, b"ping-1")

                # reset -> reset_ok
                _send_client_ws_frame(sock, 0x1, json.dumps({"type": "reset"}).encode("utf-8"))
                op, payload = _recv_server_ws_frame(sock)
                self.assertEqual(json.loads(payload.decode("utf-8"))["type"], "reset_ok")
                self.assertEqual(fake_vad.sessions[0].reset_count, 1)

                # end -> close
                _send_client_ws_frame(sock, 0x1, json.dumps({"type": "end"}).encode("utf-8"))
                op, _ = _recv_server_ws_frame(sock)
                self.assertEqual(op, 0x8)
            finally:
                sock.close()
        finally:
            srv.shutdown()
            srv.server_close()

        # 2. Disabled VAD -> HTTP 503 before upgrade
        class _NoVADEngine(_DummyEngine):
            vad_manager = None

        srv2 = ThreadingHTTPServer(("127.0.0.1", 0), cohere_asr_server.make_handler(_NoVADEngine()))
        th2 = threading.Thread(target=srv2.serve_forever, daemon=True)
        th2.start()
        try:
            host, port = srv2.server_address
            sock, head, _, _ = _ws_handshake(host, port, "/ws/vad")
            sock.close()
            self.assertIn("503", head)
        finally:
            srv2.shutdown()
            srv2.server_close()


class TestCohereASRServer(unittest.TestCase):
    def test_language_helpers(self) -> None:
        self.assertEqual(cohere_asr_server.hint_to_cohere_language("auto"), None)
        self.assertEqual(cohere_asr_server.hint_to_cohere_language("zh-CN"), "zh")
        self.assertEqual(cohere_asr_server.hint_to_cohere_language("Japanese"), "ja")
        self.assertEqual(cohere_asr_server.hint_to_cohere_language("yue"), None)

        self.assertEqual(cohere_asr_server.extract_cohere_language("<|startofcontext|><|startoftranscript|><|ja|><|pnc|><|clean|>こんにちは"), "ja")
        self.assertEqual(cohere_asr_server.extract_cohere_language("<|startoftranscript|><|zh|><|verbatim|>你好"), "zh")
        self.assertEqual(cohere_asr_server.extract_cohere_language("<|startoftranscript|><|unklang|>hello"), "")

    def test_cohere_http_endpoints_and_vad_gating(self) -> None:
        recorded_calls: List[Tuple[Optional[str], str, int]] = []

        class _MockCohereEngine:
            model_id = "CohereLabs/cohere-transcribe-2.0"
            device = "cpu"
            dtype = "float32"
            default_transcript_mode = "clean"
            vad_manager = _FakeVADManager()

            def _transcribe_chunk(self, wav: np.ndarray, cohere_lang: Optional[str], transcript_mode: str) -> tuple[str, str]:
                recorded_calls.append((cohere_lang, transcript_mode, int(wav.size)))
                return ("テスト", cohere_lang or "ja")

            infer_one = cohere_asr_server.CohereASREngine.infer_one

        engine = _MockCohereEngine()
        srv = ThreadingHTTPServer(("127.0.0.1", 0), cohere_asr_server.make_handler(engine))
        th = threading.Thread(target=srv.serve_forever, daemon=True)
        th.start()
        try:
            host, port = srv.server_address
            base = f"http://{host}:{port}"

            with urllib.request.urlopen(f"{base}/health", timeout=3) as resp:
                health = json.loads(resp.read().decode("utf-8"))
            self.assertEqual(health["status"], "ok")
            self.assertEqual(health["transcript_mode"], "clean")
            self.assertTrue(health["vad"]["enabled"])

            with urllib.request.urlopen(f"{base}/v1/models", timeout=3) as resp:
                models = json.loads(resp.read().decode("utf-8"))
            self.assertEqual(models["data"][0]["id"], "CohereLabs/cohere-transcribe-2.0")

            # Silent audio -> gated by silence/VAD fast-path without invoking _transcribe_chunk
            silent_wav = _make_wav_bytes(np.zeros(3200, dtype="<i2"))
            ct, body = _encode_multipart({"language": "auto"}, [("file", "audio.wav", silent_wav)])
            req = urllib.request.Request(f"{base}/v1/audio/transcriptions", data=body, headers={"Content-Type": ct})
            with urllib.request.urlopen(req, timeout=3) as resp:
                out = json.loads(resp.read().decode("utf-8"))
            self.assertEqual(out["text"], "")
            self.assertEqual(len(recorded_calls), 0)

            # Speech WAV -> VAD splits into 2 chunks, merged with smart_join_transcripts, transcript_mode=verbatim forwarded
            speech_wav = _make_wav_bytes(np.full(6400, 8000, dtype="<i2"))
            ct2, body2 = _encode_multipart(
                {"language": "ja", "transcript_mode": "verbatim"},
                [("file", "speech.wav", speech_wav)],
            )
            req2 = urllib.request.Request(f"{base}/v1/audio/transcriptions", data=body2, headers={"Content-Type": ct2})
            with urllib.request.urlopen(req2, timeout=3) as resp:
                out2 = json.loads(resp.read().decode("utf-8"))
            self.assertEqual(out2["text"], "テストテスト")
            self.assertEqual(out2["language"], "ja")
            self.assertEqual(len(recorded_calls), 2)
            self.assertEqual(recorded_calls[0][0], "ja")
            self.assertEqual(recorded_calls[0][1], "verbatim")

            # FunASR compat /api/v1/asr with default clean mode
            ct3, body3 = _encode_multipart(
                {"keys": "me-1", "lang": "auto"},
                [("files", "speech.wav", speech_wav)],
            )
            req3 = urllib.request.Request(f"{base}/api/v1/asr", data=body3, headers={"Content-Type": ct3})
            with urllib.request.urlopen(req3, timeout=3) as resp:
                out3 = json.loads(resp.read().decode("utf-8"))
            self.assertEqual(out3["result"][0]["key"], "me-1")
            self.assertEqual(out3["result"][0]["text"], "テストテスト")
            self.assertEqual(recorded_calls[-1][1], "clean")
        finally:
            srv.shutdown()
            srv.server_close()


if __name__ == "__main__":
    unittest.main()
