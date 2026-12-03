"""Serve the local multilingual E5 encoder through POST /v1/embeddings."""

from contextlib import asynccontextmanager
import os
from pathlib import Path

import numpy as np
import onnxruntime as ort
from fastapi import FastAPI, HTTPException
from pydantic import BaseModel, Field
from tokenizers import Tokenizer

from .embedding import unit_normalize

MODEL = "multilingual-e5-small"


@asynccontextmanager
async def lifespan(app: FastAPI):
    directory = Path(os.environ.get("EMBEDDING_MODEL_DIR", ".cache/models/multilingual-e5-small"))
    tokenizer = Tokenizer.from_file(str(directory / "tokenizer.json"))
    tokenizer.enable_truncation(max_length=512)
    tokenizer.enable_padding(pad_id=tokenizer.token_to_id("<pad>"), pad_token="<pad>")
    options = ort.SessionOptions()
    options.intra_op_num_threads = int(os.environ.get("EMBEDDING_THREADS", "4"))
    session = ort.InferenceSession(
        str(directory / "model.onnx"), sess_options=options, providers=["CPUExecutionProvider"],
    )
    app.state.tokenizer = tokenizer
    app.state.session = session
    yield


app = FastAPI(title="GroundedKB Embeddings", lifespan=lifespan)


class EmbeddingRequest(BaseModel):
    model: str
    input: str | list[str] = Field(min_length=1)


@app.get("/healthz")
def health():
    return {"status": "ok", "model": MODEL}


@app.post("/v1/embeddings")
def embeddings(request: EmbeddingRequest):
    if request.model != MODEL:
        raise HTTPException(404, "unknown embedding model")
    texts = [request.input] if isinstance(request.input, str) else request.input
    if len(texts) > 64 or any(not text.strip() for text in texts):
        raise HTTPException(400, "input must contain 1 to 64 non-empty texts")
    encodings = app.state.tokenizer.encode_batch(texts)
    session = app.state.session
    vectors = []
    token_count = 0
    for start in range(0, len(encodings), 16):
        batch = encodings[start:start + 16]
        attention = np.asarray([item.attention_mask for item in batch], dtype=np.int64)
        width = int(attention.sum(axis=1).max())
        attention = attention[:, :width].copy()
        tokens = np.asarray([item.ids[:width] for item in batch], dtype=np.int64)
        hidden, *_ = session.run(None, {
            "input_ids": tokens,
            "attention_mask": attention,
            "token_type_ids": np.zeros_like(tokens),
        })
        pooled = (hidden * attention[..., None]).sum(axis=1) / attention.sum(axis=1, keepdims=True)
        vectors.extend(unit_normalize(pooled).tolist())
        token_count += int(attention.sum())
    return {
        "object": "list",
        "model": MODEL,
        "data": [
            {"object": "embedding", "index": index, "embedding": vector}
            for index, vector in enumerate(vectors)
        ],
        "usage": {"prompt_tokens": token_count, "total_tokens": token_count},
    }
