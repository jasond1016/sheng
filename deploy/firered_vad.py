#!/usr/bin/env python3
"""Shared FireRedVAD runtime (ONNX + optional PyTorch) and stdlib RFC 6455 /ws/vad handler.

Designed for zero-framework ThreadingHTTPServer deployments:
- Top level imports only Python stdlib + numpy.
- Lazily imports onnxruntime, kaldi_native_fbank, huggingface_hub, or fireredvad on demand.
- Exposes both pre-ASR batch speech gating/splitting and real-time streaming /ws/vad.
"""

from __future__ import annotations

import base64
import hashlib
import importlib.util
import io
import json
import logging
import os
import re
import struct
import tempfile
import threading
import wave
from dataclasses import dataclass
from http import HTTPStatus
from http.server import BaseHTTPRequestHandler
from typing import Any, Dict, List, Optional, Tuple

import numpy as np

logger = logging.getLogger("firered-vad")

DEFAULT_VAD_ONNX_REPO = "Mazino0/fire-red-streaming-vad-onnx"
TARGET_SAMPLE_RATE = 16000
FRAME_SHIFT_SEC = 0.010  # 10 ms hop
WS_GUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
WS_MAX_PAYLOAD = 4 * 1024 * 1024

_CJK_CHAR_RE = re.compile(r"[\u4e00-\u9fff\u3040-\u30ff\uac00-\ud7af\u3000-\u303f\uff00-\uffef]")


def _is_cjk_boundary(left: str, right: str) -> bool:
    if not left or not right:
        return False
    return bool(_CJK_CHAR_RE.match(left[-1]) or _CJK_CHAR_RE.match(right[0]))


def smart_join_transcripts(parts: List[str]) -> str:
    """Join chunked speech transcripts cleanly across CJK and Latin boundaries."""
    cleaned = [p.strip() for p in parts if p and p.strip()]
    if not cleaned:
        return ""
    out = cleaned[0]
    for seg in cleaned[1:]:
        if _is_cjk_boundary(out, seg):
            out += seg
        else:
            out += " " + seg
    return out.strip()


def _read_kaldi_int(buf: bytes, pos: int) -> Tuple[int, int]:
    if pos >= len(buf):
        raise ValueError("unexpected EOF reading Kaldi int size")
    sz = struct.unpack_from("<b", buf, pos)[0]
    pos += 1
    if sz == 4:
        val = struct.unpack_from("<i", buf, pos)[0]
        return val, pos + 4
    if sz == 8:
        val = struct.unpack_from("<q", buf, pos)[0]
        return val, pos + 8
    raise ValueError(f"unsupported Kaldi binary integer byte width: {sz}")


def _parse_kaldi_matrix_bytes(raw: bytes) -> np.ndarray:
    idx = raw.find(b"\x00B")
    if idx >= 0:
        pos = idx + 2
        # Skip whitespace after \x00B if any, then read type token ("DM" or "FM").
        while pos < len(raw) and raw[pos:pos + 1] in (b" ", b"\t"):
            pos += 1
        tok_end = raw.find(b" ", pos)
        if tok_end < 0:
            raise ValueError("malformed Kaldi binary header (missing type token)")
        dtype_tok = raw[pos:tok_end].decode("ascii", errors="strict").strip()
        pos = tok_end + 1
        rows, pos = _read_kaldi_int(raw, pos)
        cols, pos = _read_kaldi_int(raw, pos)
        if rows <= 0 or cols <= 0:
            raise ValueError(f"invalid Kaldi matrix shape ({rows}, {cols})")
        if dtype_tok == "DM":
            arr = np.frombuffer(raw, dtype="<f8", count=rows * cols, offset=pos)
        elif dtype_tok == "FM":
            arr = np.frombuffer(raw, dtype="<f4", count=rows * cols, offset=pos)
        else:
            raise ValueError(f"unsupported Kaldi matrix token: {dtype_tok!r}")
        if arr.size != rows * cols:
            raise ValueError("truncated Kaldi binary matrix data")
        return arr.reshape(rows, cols).astype(np.float64)

    # Text-format Kaldi matrix fallback
    text = raw.decode("utf-8", errors="replace")
    lbr = text.find("[")
    rbr = text.rfind("]")
    if lbr < 0 or rbr <= lbr:
        raise ValueError("not a recognizable Kaldi matrix file")
    body = text[lbr + 1:rbr].strip()
    rows_list: List[List[float]] = []
    for line in body.splitlines():
        line = line.strip()
        if not line:
            continue
        rows_list.append([float(x) for x in line.split()])
    if not rows_list:
        raise ValueError("empty Kaldi text matrix")
    return np.asarray(rows_list, dtype=np.float64)


def load_cmvn(path: str, floor: float = 1e-20) -> Tuple[np.ndarray, np.ndarray]:
    """Load FireRedVAD CMVN (mean, inv_std) from cmvn.json or Kaldi cmvn.ark."""
    low = path.lower()
    if low.endswith(".json"):
        with open(path, "r", encoding="utf-8") as fh:
            data = json.load(fh)
        mean_raw = None
        istd_raw = None
        for mk in ("cmvn_means", "means", "mean"):
            if mk in data:
                mean_raw = data[mk]
                break
        for sk in ("cmvn_istd", "istd", "inv_std", "inv_stddev", "inv_stddevs"):
            if sk in data:
                istd_raw = data[sk]
                break
        if istd_raw is not None:
            inv_std = np.asarray(istd_raw, dtype=np.float32).reshape(-1)
        else:
            std_raw = None
            for sk in ("cmvn_std", "std", "stddev"):
                if sk in data:
                    std_raw = data[sk]
                    break
            if std_raw is not None:
                std_arr = np.maximum(np.asarray(std_raw, dtype=np.float64).reshape(-1), floor)
                inv_std = (1.0 / std_arr).astype(np.float32)
            else:
                var_raw = None
                for sk in ("cmvn_var", "var", "variance", "vars"):
                    if sk in data:
                        var_raw = data[sk]
                        break
                if var_raw is None:
                    raise ValueError(f"unsupported CMVN JSON keys in {path}: {list(data.keys())}")
                var_arr = np.maximum(np.asarray(var_raw, dtype=np.float64).reshape(-1), floor)
                inv_std = (1.0 / np.sqrt(var_arr)).astype(np.float32)
        if mean_raw is None:
            raise ValueError(f"unsupported CMVN JSON keys in {path}: {list(data.keys())}")
        mean = np.asarray(mean_raw, dtype=np.float32).reshape(-1)
        if mean.shape != inv_std.shape or mean.size == 0:
            raise ValueError(f"mismatched CMVN JSON shapes: {mean.shape} vs {inv_std.shape}")
        return mean, inv_std

    with open(path, "rb") as fh:
        raw = fh.read()

    stats: Optional[np.ndarray] = None
    try:
        stats = _parse_kaldi_matrix_bytes(raw)
    except Exception:
        if importlib.util.find_spec("kaldiio") is not None:
            import kaldiio  # type: ignore

            try:
                stats = np.asarray(kaldiio.load_mat(path), dtype=np.float64)
            except Exception:
                _, stats = next(iter(kaldiio.load_ark(path)))
                stats = np.asarray(stats, dtype=np.float64)
        else:
            raise

    if stats.ndim != 2 or stats.shape[0] < 2 or stats.shape[1] < 2:
        raise ValueError(f"unexpected CMVN matrix shape {stats.shape} in {path}")

    # Standard Kaldi GlobalCMVN stats matrix has shape (2, dim + 1) with frame count in last column.
    # Also support precomputed (2, dim) matrix (mean on row 0, inv_std on row 1) when dim is standard (e.g. 80).
    cols = stats.shape[1]
    if cols in (40, 80, 128):
        mean = stats[0, :].astype(np.float32)
        inv_std = stats[1, :].astype(np.float32)
        return mean, inv_std

    dim = cols - 1
    count = float(stats[0, dim])
    if count <= 0.0:
        raise ValueError(f"invalid CMVN frame count {count} in {path}")
    mean = stats[0, :dim] / count
    var = np.maximum((stats[1, :dim] / count) - (mean ** 2), floor)
    inv_std = 1.0 / np.sqrt(var)
    return mean.astype(np.float32), inv_std.astype(np.float32)


def _create_kaldi_fbank():
    import kaldi_native_fbank as knf  # type: ignore

    opts = knf.FbankOptions()
    opts.frame_opts.samp_freq = float(TARGET_SAMPLE_RATE)
    opts.frame_opts.frame_length_ms = 25.0
    opts.frame_opts.frame_shift_ms = 10.0
    opts.frame_opts.dither = 0.0
    opts.frame_opts.snip_edges = True
    opts.mel_opts.num_bins = 80
    return knf.OnlineFbank(opts)


def _wav_to_int16_float(wav: np.ndarray) -> np.ndarray:
    """Ensure audio samples are scaled to Kaldi's expected 16-bit PCM magnitude [-32768, 32767]."""
    arr = np.asarray(wav)
    if arr.size == 0:
        return np.zeros((0,), dtype=np.float32)
    if np.issubdtype(arr.dtype, np.integer):
        return arr.astype(np.float32)
    # Normalized float [-1, 1] -> scale by 32768.0 before Kaldi Fbank.
    f32 = arr.astype(np.float32)
    return np.clip(f32, -1.0, 1.0) * 32768.0


def extract_fbank_full(wav_f32: np.ndarray, mean: np.ndarray, inv_std: np.ndarray) -> np.ndarray:
    """Extract CMVN-normalized 80-dim Kaldi fbank features from 16 kHz float32 [-1, 1] audio."""
    samples = _wav_to_int16_float(wav_f32)
    if samples.size < 400:  # < 25 ms frame length
        return np.zeros((0, mean.shape[0]), dtype=np.float32)

    fbank = _create_kaldi_fbank()
    fbank.accept_waveform(TARGET_SAMPLE_RATE, samples.tolist())
    fbank.input_finished()
    n_frames = fbank.num_frames_ready
    if n_frames <= 0:
        return np.zeros((0, mean.shape[0]), dtype=np.float32)
    feats = np.stack([fbank.get_frame(i) for i in range(n_frames)], axis=0).astype(np.float32)
    return (feats - mean) * inv_std


class StreamFbankExtractor:
    """Incremental 80-dim Kaldi fbank extractor preserving overlap across streaming PCM chunks."""

    def __init__(self, mean: np.ndarray, inv_std: np.ndarray) -> None:
        self.mean = mean
        self.inv_std = inv_std
        self.fbank = _create_kaldi_fbank()
        self.next_frame = 0

    def reset(self) -> None:
        self.fbank = _create_kaldi_fbank()
        self.next_frame = 0

    def accept_pcm16(self, pcm16_bytes: bytes) -> np.ndarray:
        if not pcm16_bytes:
            return np.zeros((0, self.mean.shape[0]), dtype=np.float32)
        n_samples = len(pcm16_bytes) // 2
        if n_samples == 0:
            return np.zeros((0, self.mean.shape[0]), dtype=np.float32)
        pcm = np.frombuffer(pcm16_bytes[:n_samples * 2], dtype="<i2").astype(np.float32)
        self.fbank.accept_waveform(TARGET_SAMPLE_RATE, pcm.tolist())
        ready = self.fbank.num_frames_ready
        if ready <= self.next_frame:
            return np.zeros((0, self.mean.shape[0]), dtype=np.float32)
        feats = np.stack([self.fbank.get_frame(i) for i in range(self.next_frame, ready)], axis=0).astype(np.float32)
        self.next_frame = ready
        return (feats - self.mean) * self.inv_std


def probs_to_timestamps(
    probs: np.ndarray,
    threshold: float = 0.4,
    smooth_window_size: int = 5,
    min_speech_ms: int = 200,
    min_silence_ms: int = 200,
    merge_silence_ms: int = 300,
    max_speech_sec: float = 28.0,
) -> List[Tuple[float, float]]:
    """Convert frame-level (10 ms shift) speech probabilities to merged/bounded (start_s, end_s) spans."""
    arr = np.asarray(probs, dtype=np.float32).reshape(-1)
    if arr.size == 0:
        return []

    win = max(1, int(smooth_window_size))
    if win > 1 and arr.size >= win:
        kernel = np.ones((win,), dtype=np.float32) / float(win)
        padded = np.pad(arr, (win - 1, 0), mode="edge")
        smoothed = np.convolve(padded, kernel, mode="valid")
    else:
        smoothed = arr

    min_speech_frames = max(1, int(round(min_speech_ms / 10.0)))
    min_silence_frames = max(1, int(round(min_silence_ms / 10.0)))

    # Hysteresis state tracking over frame sequence
    speaking = False
    speech_start = 0
    speech_run = 0
    silence_run = 0
    raw_segments: List[Tuple[int, int]] = []

    for i, p in enumerate(smoothed):
        active = float(p) >= threshold
        if not speaking:
            if active:
                if speech_run == 0:
                    speech_start = i
                speech_run += 1
                if speech_run >= min_speech_frames:
                    speaking = True
                    silence_run = 0
            else:
                speech_run = 0
        else:
            if not active:
                silence_run += 1
                if silence_run >= min_silence_frames:
                    seg_end = max(speech_start + 1, i - silence_run + 1)
                    raw_segments.append((speech_start, seg_end))
                    speaking = False
                    speech_run = 0
                    silence_run = 0
            else:
                silence_run = 0

    if speaking:
        seg_end = len(smoothed) - silence_run if silence_run > 0 else len(smoothed)
        if seg_end > speech_start:
            raw_segments.append((speech_start, seg_end))

    if not raw_segments:
        return []

    # Merge short gaps
    merge_frames = max(0, int(round(merge_silence_ms / 10.0)))
    merged: List[Tuple[int, int]] = [raw_segments[0]]
    for st, ed in raw_segments[1:]:
        prev_st, prev_ed = merged[-1]
        if st - prev_ed <= merge_frames:
            merged[-1] = (prev_st, ed)
        else:
            merged.append((st, ed))

    # Split overly long segments at lowest-probability valley in the second half
    max_frames = max(100, int(round(max_speech_sec / FRAME_SHIFT_SEC)))
    final_segments: List[Tuple[int, int]] = []
    for st, ed in merged:
        cur_st = st
        while ed - cur_st > max_frames:
            search_lo = cur_st + max_frames // 2
            search_hi = min(ed, cur_st + max_frames)
            if search_hi > search_lo:
                valley_rel = int(np.argmin(smoothed[search_lo:search_hi]))
                split_pt = search_lo + valley_rel
            else:
                split_pt = cur_st + max_frames
            if split_pt <= cur_st:
                split_pt = cur_st + max_frames
            final_segments.append((cur_st, split_pt))
            cur_st = split_pt
        if ed > cur_st:
            final_segments.append((cur_st, ed))

    return [(round(st * FRAME_SHIFT_SEC, 3), round(ed * FRAME_SHIFT_SEC, 3)) for st, ed in final_segments]


def extract_speech_chunks(
    wav: np.ndarray,
    timestamps: List[Tuple[float, float]],
    sample_rate: int = TARGET_SAMPLE_RATE,
    pad_ms: int = 150,
    max_segment_sec: float = 28.0,
) -> List[np.ndarray]:
    """Slice wav into padded speech chunks, merging overlapping neighboring spans up to max_segment_sec."""
    if wav.size == 0 or not timestamps:
        return []
    total = int(wav.shape[0])
    pad_samples = max(0, int(round(pad_ms * sample_rate / 1000.0)))
    max_samples = max(sample_rate, int(round(max_segment_sec * sample_rate)))

    padded_ranges: List[Tuple[int, int]] = []
    for st_s, ed_s in timestamps:
        s_idx = max(0, int(round(st_s * sample_rate)) - pad_samples)
        e_idx = min(total, int(round(ed_s * sample_rate)) + pad_samples)
        if e_idx <= s_idx:
            continue
        if padded_ranges and s_idx <= padded_ranges[-1][1] and (e_idx - padded_ranges[-1][0]) <= max_samples:
            padded_ranges[-1] = (padded_ranges[-1][0], max(padded_ranges[-1][1], e_idx))
        else:
            padded_ranges.append((s_idx, e_idx))

    return [np.ascontiguousarray(wav[s:e], dtype=np.float32) for s, e in padded_ranges if e > s]


@dataclass
class VADConfig:
    threshold: float = 0.40
    min_speech_ms: int = 160
    min_silence_ms: int = 300
    smooth_window_size: int = 5


class HysteresisState:
    """Streaming frame-by-frame speech state machine with min speech / min silence hysteresis."""

    def __init__(self, threshold: float = 0.40, min_speech_ms: int = 160, min_silence_ms: int = 300) -> None:
        self.threshold = float(threshold)
        self.min_speech_frames = max(1, int(round(min_speech_ms / 10.0)))
        self.min_silence_frames = max(1, int(round(min_silence_ms / 10.0)))
        self.speaking = False
        self.speech_run = 0
        self.silence_run = 0
        self.last_prob = 0.0

    def reset(self) -> None:
        self.speaking = False
        self.speech_run = 0
        self.silence_run = 0
        self.last_prob = 0.0

    def step_probs(self, probs: np.ndarray) -> Tuple[bool, float]:
        arr = np.asarray(probs, dtype=np.float32).reshape(-1)
        if arr.size == 0:
            return self.speaking, self.last_prob
        for raw_p in arr:
            p = float(raw_p)
            self.last_prob = p
            active = p >= self.threshold
            if not self.speaking:
                if active:
                    self.speech_run += 1
                    if self.speech_run >= self.min_speech_frames:
                        self.speaking = True
                        self.silence_run = 0
                else:
                    self.speech_run = 0
            else:
                if not active:
                    self.silence_run += 1
                    if self.silence_run >= self.min_silence_frames:
                        self.speaking = False
                        self.speech_run = 0
                        self.silence_run = 0
                else:
                    self.silence_run = 0
        return self.speaking, self.last_prob


class OnnxStreamSession:
    """Per-connection streaming FireRedVAD session backed by OnnxFireRedVAD."""

    def __init__(self, parent: "OnnxFireRedVAD", cfg: VADConfig) -> None:
        self.parent = parent
        self.cfg = cfg
        self.extractor = StreamFbankExtractor(parent.mean, parent.inv_std)
        self.hysteresis = HysteresisState(cfg.threshold, cfg.min_speech_ms, cfg.min_silence_ms)
        self.caches: Dict[str, np.ndarray] = {}
        self.feat_history = np.zeros((0, parent.mean.shape[0]), dtype=np.float32)
        self.reset()

    def reset(self) -> None:
        self.extractor.reset()
        self.hysteresis.reset()
        self.feat_history = np.zeros((0, self.parent.mean.shape[0]), dtype=np.float32)
        self.caches = {
            name: np.zeros(shape, dtype=dtype)
            for name, shape, dtype in self.parent.cache_specs
        }

    def feed_pcm16(self, pcm16_bytes: bytes) -> Tuple[bool, float]:
        feats = self.extractor.accept_pcm16(pcm16_bytes)
        if feats.shape[0] == 0:
            return self.hysteresis.speaking, self.hysteresis.last_prob

        if self.parent.is_streaming:
            probs, self.caches = self.parent.run_streaming_chunk(feats, self.caches)
        else:
            # Sliding context fallback if a non-streaming ONNX graph was supplied
            self.feat_history = np.concatenate([self.feat_history, feats], axis=0)[-150:]
            probs_all = self.parent.run_non_streaming(self.feat_history)
            probs = probs_all[-feats.shape[0]:]
        return self.hysteresis.step_probs(probs)


def _resolve_ort_dtype(ort_type: str) -> Any:
    if "float16" in ort_type:
        return np.float16
    if "int64" in ort_type:
        return np.int64
    if "int32" in ort_type:
        return np.int32
    return np.float32


def _resolve_cache_shape(raw_shape: List[Any]) -> Tuple[int, ...]:
    dims: List[int] = []
    for idx, d in enumerate(raw_shape):
        if isinstance(d, int) and d > 0:
            dims.append(d)
        elif idx == 0:
            dims.append(1)
        elif idx == len(raw_shape) - 1:
            dims.append(10)
        else:
            dims.append(128)
    return tuple(dims)


class OnnxFireRedVAD:
    """CPU ONNX Runtime FireRedVAD engine supporting both streaming and non-streaming ONNX graphs."""

    backend_name = "firered-onnx"

    def __init__(self, onnx_path: str, cmvn_path: str, default_threshold: float = 0.40) -> None:
        import onnxruntime as ort  # type: ignore

        self.onnx_path = onnx_path
        self.cmvn_path = cmvn_path
        self.default_threshold = float(default_threshold)
        self.mean, self.inv_std = load_cmvn(cmvn_path)

        sess_opts = ort.SessionOptions()
        sess_opts.intra_op_num_threads = 2
        sess_opts.inter_op_num_threads = 1
        self.session = ort.InferenceSession(onnx_path, sess_options=sess_opts, providers=["CPUExecutionProvider"])

        inputs = self.session.get_inputs()
        self.feat_name = ""
        self.feat_dtype = np.float32
        self.cache_specs: List[Tuple[str, Tuple[int, ...], Any]] = []
        for meta in inputs:
            lname = meta.name.lower()
            if "cache" in lname:
                self.cache_specs.append((meta.name, _resolve_cache_shape(list(meta.shape)), _resolve_ort_dtype(meta.type)))
            elif not self.feat_name:
                self.feat_name = meta.name
                self.feat_dtype = _resolve_ort_dtype(meta.type)

        if not self.feat_name and inputs:
            self.feat_name = inputs[0].name
            self.feat_dtype = _resolve_ort_dtype(inputs[0].type)

        self.is_streaming = len(self.cache_specs) > 0
        self._infer_lock = threading.Lock()
        logger.info(
            "FireRedVAD ONNX ready (%s, streaming=%s, caches=%d)",
            os.path.basename(onnx_path),
            self.is_streaming,
            len(self.cache_specs),
        )

    def run_streaming_chunk(
        self,
        feats: np.ndarray,
        caches: Dict[str, np.ndarray],
    ) -> Tuple[np.ndarray, Dict[str, np.ndarray]]:
        feed: Dict[str, Any] = {self.feat_name: feats[None, :, :].astype(self.feat_dtype)}
        feed.update(caches)
        with self._infer_lock:
            outputs = self.session.run(None, feed)
        probs = np.asarray(outputs[0], dtype=np.float32).reshape(-1)
        next_caches: Dict[str, np.ndarray] = {}
        for idx, (cname, _, _) in enumerate(self.cache_specs):
            if 1 + idx < len(outputs):
                next_caches[cname] = outputs[1 + idx]
            else:
                next_caches[cname] = caches[cname]
        return probs, next_caches

    def run_non_streaming(self, feats: np.ndarray) -> np.ndarray:
        feed: Dict[str, Any] = {self.feat_name: feats[None, :, :].astype(self.feat_dtype)}
        with self._infer_lock:
            outputs = self.session.run(None, feed)
        return np.asarray(outputs[0], dtype=np.float32).reshape(-1)

    def detect_probs(self, wav_f32: np.ndarray) -> np.ndarray:
        feats = extract_fbank_full(wav_f32, self.mean, self.inv_std)
        if feats.shape[0] == 0:
            return np.zeros((0,), dtype=np.float32)
        if not self.is_streaming:
            return self.run_non_streaming(feats)

        caches = {name: np.zeros(shape, dtype=dtype) for name, shape, dtype in self.cache_specs}
        probs_parts: List[np.ndarray] = []
        chunk_frames = 500
        for start in range(0, feats.shape[0], chunk_frames):
            p_chunk, caches = self.run_streaming_chunk(feats[start:start + chunk_frames], caches)
            probs_parts.append(p_chunk)
        return np.concatenate(probs_parts, axis=0) if probs_parts else np.zeros((0,), dtype=np.float32)

    def detect(
        self,
        wav_f32: np.ndarray,
        threshold: Optional[float] = None,
        min_speech_ms: int = 200,
        min_silence_ms: int = 200,
        max_speech_sec: float = 28.0,
    ) -> List[Tuple[float, float]]:
        thr = self.default_threshold if threshold is None else float(threshold)
        probs = self.detect_probs(wav_f32)
        return probs_to_timestamps(
            probs,
            threshold=thr,
            min_speech_ms=min_speech_ms,
            min_silence_ms=min_silence_ms,
            max_speech_sec=max_speech_sec,
        )

    def create_stream_session(self, cfg: VADConfig) -> OnnxStreamSession:
        return OnnxStreamSession(self, cfg)


class TorchStreamSession:
    """Per-connection streaming FireRedVAD session backed by official fireredvad package."""

    def __init__(self, stream_vad_factory: Any, cfg: VADConfig) -> None:
        self._factory = stream_vad_factory
        self.cfg = cfg
        self.vad = self._factory(cfg)
        self.speaking = False
        self.last_prob = 0.0

    def reset(self) -> None:
        self.vad = self._factory(self.cfg)
        self.speaking = False
        self.last_prob = 0.0

    def feed_pcm16(self, pcm16_bytes: bytes) -> Tuple[bool, float]:
        n_samples = len(pcm16_bytes) // 2
        if n_samples == 0:
            return self.speaking, self.last_prob
        pcm_i16 = np.frombuffer(pcm16_bytes[:n_samples * 2], dtype="<i2")
        results = self.vad.detect_chunk(pcm_i16)
        for fr in results or []:
            prob = getattr(fr, "raw_prob", getattr(fr, "smoothed_prob", getattr(fr, "prob", None)))
            if prob is not None:
                self.last_prob = float(prob)
            if getattr(fr, "is_speech_start", False):
                self.speaking = True
            if getattr(fr, "is_speech_end", False):
                self.speaking = False
            if hasattr(fr, "is_speech"):
                self.speaking = bool(fr.is_speech)
        return self.speaking, self.last_prob


class TorchFireRedVAD:
    """Fallback wrapper around the official PyTorch `fireredvad` package when weights are present."""

    backend_name = "firered-torch"

    def __init__(self, model_dir: str, default_threshold: float = 0.40) -> None:
        from fireredvad import FireRedStreamVad, FireRedStreamVadConfig, FireRedVad, FireRedVadConfig  # type: ignore

        self.model_dir = model_dir
        self.default_threshold = float(default_threshold)
        self._vad_dir = os.path.join(model_dir, "VAD") if os.path.isdir(os.path.join(model_dir, "VAD")) else model_dir
        self._stream_dir = os.path.join(model_dir, "Stream-VAD") if os.path.isdir(os.path.join(model_dir, "Stream-VAD")) else model_dir

        self._lock = threading.Lock()
        cfg = FireRedVadConfig(use_gpu=False, speech_threshold=self.default_threshold)
        self.vad = FireRedVad.from_pretrained(self._vad_dir, cfg)
        self._stream_cls = FireRedStreamVad
        self._stream_cfg_cls = FireRedStreamVadConfig

    def detect(
        self,
        wav_f32: np.ndarray,
        threshold: Optional[float] = None,
        min_speech_ms: int = 200,
        min_silence_ms: int = 200,
        max_speech_sec: float = 28.0,
    ) -> List[Tuple[float, float]]:
        del min_speech_ms, min_silence_ms, max_speech_sec
        if wav_f32.size == 0:
            return []
        pcm_i16 = (np.clip(wav_f32, -1.0, 1.0) * 32767.0).astype(np.int16)
        with tempfile.NamedTemporaryFile(suffix=".wav", delete=False) as tf:
            tmp_path = tf.name
        try:
            with wave.open(tmp_path, "wb") as wf:
                wf.setnchannels(1)
                wf.setsampwidth(2)
                wf.setframerate(TARGET_SAMPLE_RATE)
                wf.writeframes(pcm_i16.tobytes())
            with self._lock:
                res, probs = self.vad.detect(tmp_path)
            if threshold is not None and probs is not None:
                return probs_to_timestamps(np.asarray(probs, dtype=np.float32), threshold=float(threshold))
            ts = res.get("timestamps", []) if isinstance(res, dict) else []
            return [(float(a), float(b)) for a, b in ts]
        finally:
            try:
                os.remove(tmp_path)
            except OSError:
                pass

    def create_stream_session(self, cfg: VADConfig) -> TorchStreamSession:
        def _build(c: VADConfig) -> Any:
            sc = self._stream_cfg_cls(
                use_gpu=False,
                speech_threshold=float(c.threshold),
                min_speech_frame=max(1, int(round(c.min_speech_ms / 10.0))),
                min_silence_frame=max(1, int(round(c.min_silence_ms / 10.0))),
            )
            return self._stream_cls.from_pretrained(self._stream_dir, sc)

        return TorchStreamSession(_build, cfg)


class FireRedVADManager:
    """High-level pre-ASR gating/chunking + streaming WebSocket session factory."""

    def __init__(self, engine: Any) -> None:
        self.engine = engine
        self.backend_name: str = getattr(engine, "backend_name", "firered-vad")

    def detect_timestamps(self, wav_f32: np.ndarray, threshold: Optional[float] = None) -> List[Tuple[float, float]]:
        return self.engine.detect(wav_f32, threshold=threshold)

    def detect_and_extract(
        self,
        wav_f32: np.ndarray,
        threshold: Optional[float] = None,
        pad_ms: int = 150,
        max_segment_sec: float = 28.0,
    ) -> List[np.ndarray]:
        if wav_f32.size == 0:
            return []
        ts = self.detect_timestamps(wav_f32, threshold=threshold)
        if not ts:
            return []
        return extract_speech_chunks(
            wav_f32,
            ts,
            sample_rate=TARGET_SAMPLE_RATE,
            pad_ms=pad_ms,
            max_segment_sec=max_segment_sec,
        )

    def create_stream_session(
        self,
        threshold: Optional[float] = None,
        min_speech_ms: int = 160,
        min_silence_ms: int = 300,
    ) -> Any:
        thr = float(getattr(self.engine, "default_threshold", 0.40) if threshold is None else threshold)
        cfg = VADConfig(threshold=thr, min_speech_ms=min_speech_ms, min_silence_ms=min_silence_ms)
        return self.engine.create_stream_session(cfg)


def _find_onnx_and_cmvn(root_dir: str) -> Optional[Tuple[str, str]]:
    if os.path.isfile(root_dir) and root_dir.lower().endswith(".onnx"):
        parent = os.path.dirname(root_dir)
        for cand in ("cmvn.json", "cmvn.ark"):
            p = os.path.join(parent, cand)
            if os.path.isfile(p):
                return root_dir, p
        return None

    if not os.path.isdir(root_dir):
        return None

    onnx_candidates: List[str] = []
    cmvn_candidates: List[str] = []
    for cur_root, _, files in os.walk(root_dir):
        for fn in files:
            low = fn.lower()
            full = os.path.join(cur_root, fn)
            if low.endswith(".onnx"):
                onnx_candidates.append(full)
            elif low in ("cmvn.json", "cmvn.ark"):
                cmvn_candidates.append(full)

    if not onnx_candidates or not cmvn_candidates:
        return None

    def _onnx_rank(p: str) -> Tuple[int, str]:
        name = os.path.basename(p).lower()
        if "stream" in name:
            return (0, p)
        if name == "firered_vad.onnx":
            return (1, p)
        return (2, p)

    def _cmvn_rank(p: str) -> Tuple[int, str]:
        name = os.path.basename(p).lower()
        return (0 if name == "cmvn.json" else 1, p)

    onnx_candidates.sort(key=_onnx_rank)
    cmvn_candidates.sort(key=_cmvn_rank)
    return onnx_candidates[0], cmvn_candidates[0]


def _local_vad_candidates(model_spec: str) -> List[str]:
    cands: List[str] = []
    if model_spec:
        cands.append(model_spec)
    here = os.path.dirname(os.path.abspath(__file__))
    cands.extend([
        os.path.join(here, "models", "FireRedVAD"),
        "/srv/live-transcribe/models/FireRedVAD",
        "/models/FireRedVAD",
    ])
    return cands


def _resolve_vad_dir(model_spec: str) -> str:
    for cand in _local_vad_candidates(model_spec):
        if os.path.exists(cand):
            return cand

    if importlib.util.find_spec("huggingface_hub") is None:
        raise RuntimeError(
            "FireRedVAD model not found locally and `huggingface_hub` is not installed. "
            "Install `huggingface-hub` or pass --vad-model /path/to/FireRedVAD."
        )
    from huggingface_hub import snapshot_download  # type: ignore

    repo_id = model_spec.strip() or DEFAULT_VAD_ONNX_REPO
    return snapshot_download(repo_id=repo_id)


def maybe_create_vad(
    mode: str = "auto",
    model_spec: str = DEFAULT_VAD_ONNX_REPO,
    backend: str = "auto",
    threshold: float = 0.40,
) -> Optional[FireRedVADManager]:
    """Construct FireRedVADManager according to mode ('auto' | 'firered' | 'none')."""
    norm_mode = (mode or "auto").strip().lower()
    if norm_mode in {"none", "off", "disabled", "fsmn"}:
        return None

    strict = norm_mode == "firered"
    req_backend = (backend or "auto").strip().lower()

    try:
        has_ort = importlib.util.find_spec("onnxruntime") is not None
        has_knf = importlib.util.find_spec("kaldi_native_fbank") is not None
        has_torch_vad = importlib.util.find_spec("fireredvad") is not None

        if req_backend == "onnx" or (req_backend == "auto" and has_ort and has_knf):
            if not (has_ort and has_knf):
                raise RuntimeError("ONNX FireRedVAD requires `onnxruntime` and `kaldi-native-fbank`.")
            resolved = _resolve_vad_dir(model_spec or DEFAULT_VAD_ONNX_REPO)
            pair = _find_onnx_and_cmvn(resolved)
            if pair is None and not os.path.isdir(model_spec):
                # Try explicit default ONNX repo if user passed an incompatible local folder
                resolved = _resolve_vad_dir(DEFAULT_VAD_ONNX_REPO)
                pair = _find_onnx_and_cmvn(resolved)
            if pair is None:
                raise RuntimeError(f"Could not find .onnx and cmvn.json/cmvn.ark under {resolved}")
            onnx_path, cmvn_path = pair
            return FireRedVADManager(OnnxFireRedVAD(onnx_path, cmvn_path, default_threshold=threshold))

        if req_backend in ("torch", "auto") and has_torch_vad:
            resolved = _resolve_vad_dir(model_spec or "FireRedTeam/FireRedVAD")
            return FireRedVADManager(TorchFireRedVAD(resolved, default_threshold=threshold))

        missing = []
        if not has_ort:
            missing.append("onnxruntime")
        if not has_knf:
            missing.append("kaldi-native-fbank")
        raise RuntimeError(
            "FireRedVAD dependencies not installed (" + ", ".join(missing) + "). "
            "Install with: pip install onnxruntime kaldi-native-fbank huggingface-hub"
        )
    except Exception as exc:
        if strict:
            raise RuntimeError(f"Failed to initialize FireRedVAD: {exc}") from exc
        logger.warning("FireRedVAD disabled (falling back cleanly): %s", exc)
        return None


# ---------------------------------------------------------------------------
# Pure-stdlib RFC 6455 WebSocket server support for /ws/vad
# ---------------------------------------------------------------------------

def is_websocket_upgrade(headers: Any) -> bool:
    upgrade = (headers.get("Upgrade") or "").strip().lower()
    connection = (headers.get("Connection") or "").strip().lower()
    return upgrade == "websocket" and "upgrade" in connection


def _ws_read_exact(rfile: Any, n: int) -> bytes:
    buf = bytearray()
    while len(buf) < n:
        chunk = rfile.read(n - len(buf))
        if not chunk:
            raise EOFError("unexpected EOF on WebSocket stream")
        buf.extend(chunk)
    return bytes(buf)


def _ws_read_message(rfile: Any) -> Tuple[int, bytes]:
    msg_op: Optional[int] = None
    chunks: List[bytes] = []

    while True:
        hdr = _ws_read_exact(rfile, 2)
        b0, b1 = hdr[0], hdr[1]
        fin = bool(b0 & 0x80)
        op = b0 & 0x0F
        masked = bool(b1 & 0x80)
        plen = b1 & 0x7F

        if plen == 126:
            plen = struct.unpack("!H", _ws_read_exact(rfile, 2))[0]
        elif plen == 127:
            plen = struct.unpack("!Q", _ws_read_exact(rfile, 8))[0]

        if plen > WS_MAX_PAYLOAD:
            raise ValueError(f"WebSocket payload too large: {plen}")

        mask = _ws_read_exact(rfile, 4) if masked else b""
        payload = _ws_read_exact(rfile, plen) if plen > 0 else b""
        if masked and payload:
            arr = np.frombuffer(payload, dtype=np.uint8).copy()
            m_arr = np.frombuffer(mask, dtype=np.uint8)
            arr ^= np.resize(m_arr, arr.size)
            payload = arr.tobytes()

        if op in (0x8, 0x9, 0xA):
            return op, payload
        if op in (0x1, 0x2):
            msg_op = op
            chunks = [payload]
            if fin:
                return msg_op, payload
        elif op == 0x0:
            if msg_op is None:
                raise ValueError("unexpected continuation frame")
            chunks.append(payload)
            if sum(len(c) for c in chunks) > WS_MAX_PAYLOAD:
                raise ValueError("fragmented WebSocket message too large")
            if fin:
                return msg_op, b"".join(chunks)
        else:
            raise ValueError(f"unsupported WebSocket opcode 0x{op:x}")


def _ws_write_frame(wfile: Any, lock: threading.Lock, opcode: int, payload: bytes) -> None:
    n = len(payload)
    if n <= 125:
        header = struct.pack("!BB", 0x80 | (opcode & 0x0F), n)
    elif n <= 65535:
        header = struct.pack("!BBH", 0x80 | (opcode & 0x0F), 126, n)
    else:
        header = struct.pack("!BBQ", 0x80 | (opcode & 0x0F), 127, n)
    with lock:
        wfile.write(header)
        if n > 0:
            wfile.write(payload)
        wfile.flush()


def _ws_send_json(wfile: Any, lock: threading.Lock, payload: Any) -> None:
    raw = json.dumps(payload, ensure_ascii=False).encode("utf-8")
    _ws_write_frame(wfile, lock, 0x1, raw)


def handle_vad_websocket(handler: BaseHTTPRequestHandler, vad_manager: Optional[FireRedVADManager]) -> None:
    """Handle GET /ws/vad upgrade and stream PCM16 frames through FireRedVAD."""
    if vad_manager is None:
        raw = json.dumps({"detail": "FireRedVAD is not enabled on this server"}).encode("utf-8")
        handler.send_response(HTTPStatus.SERVICE_UNAVAILABLE)
        handler.send_header("Content-Type", "application/json; charset=utf-8")
        handler.send_header("Content-Length", str(len(raw)))
        handler.send_header("Connection", "close")
        handler.end_headers()
        handler.wfile.write(raw)
        handler.close_connection = True
        return

    sec_key = (handler.headers.get("Sec-WebSocket-Key") or "").strip()
    if not sec_key:
        raw = json.dumps({"detail": "missing Sec-WebSocket-Key"}).encode("utf-8")
        handler.send_response(HTTPStatus.BAD_REQUEST)
        handler.send_header("Content-Type", "application/json; charset=utf-8")
        handler.send_header("Content-Length", str(len(raw)))
        handler.send_header("Connection", "close")
        handler.end_headers()
        handler.wfile.write(raw)
        handler.close_connection = True
        return

    accept = base64.b64encode(hashlib.sha1((sec_key + WS_GUID).encode("ascii")).digest()).decode("ascii")
    handler.send_response(HTTPStatus.SWITCHING_PROTOCOLS)
    handler.send_header("Upgrade", "websocket")
    handler.send_header("Connection", "Upgrade")
    handler.send_header("Sec-WebSocket-Accept", accept)
    handler.end_headers()
    handler.close_connection = True

    write_lock = threading.Lock()
    session: Optional[Any] = None

    try:
        while True:
            op, payload = _ws_read_message(handler.rfile)
            if op == 0x8:  # Close
                try:
                    _ws_write_frame(handler.wfile, write_lock, 0x8, struct.pack("!H", 1000))
                except Exception:
                    pass
                break
            if op == 0x9:  # Ping
                _ws_write_frame(handler.wfile, write_lock, 0xA, payload[:125])
                continue
            if op == 0xA:  # Pong
                continue

            if op == 0x1:  # Text JSON
                try:
                    msg = json.loads(payload.decode("utf-8"))
                except Exception as exc:
                    _ws_send_json(handler.wfile, write_lock, {"type": "error", "detail": f"invalid JSON: {exc}"})
                    continue

                mtype = str(msg.get("type") or "").strip().lower()
                if mtype == "start":
                    thr = msg.get("threshold")
                    min_sp = int(msg.get("min_speech_ms") or 160)
                    min_si = int(msg.get("min_silence_ms") or 300)
                    session = vad_manager.create_stream_session(
                        threshold=float(thr) if thr is not None else None,
                        min_speech_ms=min_sp,
                        min_silence_ms=min_si,
                    )
                    _ws_send_json(handler.wfile, write_lock, {
                        "type": "ready",
                        "backend": vad_manager.backend_name,
                    })
                elif mtype == "reset":
                    if session is not None:
                        session.reset()
                    _ws_send_json(handler.wfile, write_lock, {"type": "reset_ok"})
                elif mtype == "end":
                    try:
                        _ws_write_frame(handler.wfile, write_lock, 0x8, struct.pack("!H", 1000))
                    except Exception:
                        pass
                    break
                continue

            if op == 0x2:  # Binary PCM16 16kHz mono
                if session is None:
                    session = vad_manager.create_stream_session()
                speaking, prob = session.feed_pcm16(payload)
                _ws_send_json(handler.wfile, write_lock, {
                    "type": "vad",
                    "speaking": bool(speaking),
                    "prob": round(float(prob), 4),
                })
    except (EOFError, BrokenPipeError, ConnectionResetError):
        pass
    except Exception as exc:
        logger.debug("VAD WebSocket closed with error: %s", exc)
        try:
            _ws_send_json(handler.wfile, write_lock, {"type": "error", "detail": str(exc)})
        except Exception:
            pass
