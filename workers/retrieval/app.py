"""GroundedKB retrieval service.

The BM25 / hit-window / RRF algorithm is ported from the legacy project in
T1.2. The service loads a JSONL corpus when ``RETRIEVAL_CORPUS`` is set;
without a corpus the API returns an empty result set rather than fake hits.
"""

from __future__ import annotations

import os
import uuid
from pathlib import Path

from fastapi import FastAPI, HTTPException, Request
from fastapi.exceptions import RequestValidationError
from fastapi.responses import JSONResponse
from pydantic import BaseModel, ConfigDict, Field

from core.text import page_lines

from .config import load_config
from .corpus import load_pages_jsonl
from .documents import load_documents_manifest
from .pipeline import build_channel


class Health(BaseModel):
    status: str = "ok"
    service: str = "retrieval"


class Locator(BaseModel):
    page: int = Field(ge=1)
    line_start: int = Field(ge=1)
    line_end: int = Field(ge=1)
    section: str | None = None


class SearchRequest(BaseModel):
    model_config = ConfigDict(extra="forbid")

    query: str = Field(min_length=1, max_length=2000)
    filters: dict[str, str] = Field(default_factory=dict)
    top_k: int = Field(default=5, ge=1, le=50)


class Anchor(BaseModel):
    line_start: int = Field(ge=1)
    line_end: int = Field(ge=1)


class SearchHit(BaseModel):
    chunk_id: str
    document_id: str
    text: str
    locator: Locator
    anchor: Anchor
    anchor_text: str
    channels: list[str] = Field(min_length=1)
    score: float
    matched_terms: list[str] = Field(default_factory=list)


class SearchResponse(BaseModel):
    hits: list[SearchHit] = Field(default_factory=list)


class ReadRequest(BaseModel):
    model_config = ConfigDict(extra="forbid")

    document_id: str = Field(min_length=1, max_length=128)
    page: int = Field(ge=1)
    line_start: int | None = Field(default=None, ge=1)
    line_end: int | None = Field(default=None, ge=1)


class ReadResponse(BaseModel):
    document_id: str
    page: int
    line_start: int
    line_end: int
    total_lines: int
    text: str
    numbered_text: str
    title: str | None = None
    category: str | None = None
    visibility: str | None = None
    lifecycle_status: str | None = None


def _default_index():
    config = load_config(os.getenv("RETRIEVAL_CONFIG"))
    channel = os.getenv("RETRIEVAL_CHANNEL") or str(config["default_channel"])

    corpus = os.getenv("RETRIEVAL_CORPUS")
    pages = load_pages_jsonl(Path(corpus)) if corpus else []

    manifest = Path(
        os.getenv("RETRIEVAL_MANIFEST", "data/manifests/documents.json")
    )
    documents = load_documents_manifest(manifest) if manifest.exists() else {}
    return build_channel(channel, pages, documents, config)


def create_app(index=None) -> FastAPI:
    """Build the app; tests inject an index, production reads the environment."""

    active = index if index is not None else _default_index()
    application = FastAPI(title="GroundedKB Retrieval", version="0.1.0")
    application.state.index = active

    @application.middleware("http")
    async def request_id_middleware(request: Request, call_next):
        request_id = request.headers.get("X-Request-ID") or f"req_{uuid.uuid4().hex}"
        request.state.request_id = request_id
        response = await call_next(request)
        response.headers["X-Request-ID"] = request_id
        return response

    @application.exception_handler(HTTPException)
    async def http_error(_request: Request, exc: HTTPException) -> JSONResponse:
        code = "not_found" if exc.status_code == 404 else "invalid_request"
        return JSONResponse(
            status_code=exc.status_code,
            content={
                "error": {
                    "code": code,
                    "message": str(exc.detail),
                }
            },
        )

    @application.exception_handler(RequestValidationError)
    async def validation_error(_request: Request, exc: RequestValidationError) -> JSONResponse:
        messages = []
        for item in exc.errors():
            location = ".".join(str(part) for part in item.get("loc", ()))
            messages.append(f"{location}: {item.get('msg', 'invalid')}")
        return JSONResponse(
            status_code=400,
            content={
                "error": {
                    "code": "invalid_request",
                    "message": "; ".join(messages) or "invalid request",
                }
            },
        )

    @application.get("/healthz", response_model=Health, tags=["system"])
    def healthz() -> Health:
        return Health()

    @application.post(
        "/search",
        response_model=SearchResponse,
        response_model_exclude_none=True,
        tags=["retrieval"],
    )
    def search(request: SearchRequest) -> SearchResponse:
        try:
            hits = active.search(
                request.query,
                top_k=request.top_k,
                filters=request.filters,
            )
        except ValueError as exc:
            raise HTTPException(status_code=400, detail=str(exc)) from exc
        return SearchResponse(
            hits=[SearchHit(**hit.to_contract()) for hit in hits]
        )

    @application.post(
        "/read",
        response_model=ReadResponse,
        response_model_exclude_none=True,
        tags=["retrieval"],
    )
    def read_page(request: ReadRequest) -> ReadResponse:
        if (
            request.line_start is not None
            and request.line_end is not None
            and request.line_end < request.line_start
        ):
            raise HTTPException(
                status_code=400,
                detail="line_end must be >= line_start",
            )

        page_reader = getattr(active, "page_text", None)
        raw_page = page_reader(request.document_id, request.page) if callable(page_reader) else ""
        lines = page_lines(raw_page)
        if not lines:
            raise HTTPException(
                status_code=404,
                detail=f"page not found: {request.document_id} p.{request.page}",
            )

        total_lines = len(lines)
        start = request.line_start or 1
        end = min(request.line_end or total_lines, total_lines)
        if start > total_lines:
            raise HTTPException(
                status_code=404,
                detail=f"line_start {start} exceeds total_lines {total_lines}",
            )

        slice_lines = lines[start - 1 : end]
        numbered = "\n".join(
            f"{number}: {line}"
            for number, line in enumerate(slice_lines, start=start)
        )
        documents = getattr(active, "documents", {}) or {}
        meta = documents.get(request.document_id)
        return ReadResponse(
            document_id=request.document_id,
            page=request.page,
            line_start=start,
            line_end=end,
            total_lines=total_lines,
            text="\n".join(slice_lines),
            numbered_text=numbered,
            title=(meta.title or None) if meta is not None else None,
            category=(meta.category or None) if meta is not None else None,
            visibility=(meta.visibility or None) if meta is not None else None,
            lifecycle_status=(meta.lifecycle_status or None) if meta is not None else None,
        )

    return application


app = create_app()
