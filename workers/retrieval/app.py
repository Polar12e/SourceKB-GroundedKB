"""GroundedKB retrieval service.

The BM25 / hit-window / RRF algorithm is ported from the legacy project in
T1.2. The service loads a JSONL corpus when ``RETRIEVAL_CORPUS`` is set;
without a corpus the API returns an empty result set rather than fake hits.
"""

from __future__ import annotations

import logging
import os
import threading
import uuid
from collections.abc import Callable, Mapping
from contextlib import asynccontextmanager
from pathlib import Path

from fastapi import FastAPI, HTTPException, Request
from fastapi.exceptions import RequestValidationError
from fastapi.responses import JSONResponse
from pydantic import BaseModel, ConfigDict, Field
from psycopg import Error as PostgresError

from core.retrieval.config import PGVECTOR_CHANNELS, load_config
from core.retrieval.corpus import load_pages_jsonl
from core.retrieval.documents import load_documents_manifest
from core.text import page_lines
from workers.embedding.embedding import EmbeddingError

from .access import AccessPolicy
from .filters import matches_filters, normalize_filters
from .pipeline import build_channel
from .publication import Publisher

log = logging.getLogger(__name__)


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
    source_url: str | None = None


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
    source_url: str | None = None


class ListDocumentsRequest(BaseModel):
    model_config = ConfigDict(extra="forbid")

    filters: dict[str, str] = Field(default_factory=dict)


class DocumentSummary(BaseModel):
    document_id: str
    title: str = ""
    company: str = ""
    year: int = 0
    doc_type: str = ""
    category: str = ""
    visibility: str = ""
    lifecycle_status: str = ""
    effective_date: str = ""
    page_count: int = 0
    source_url: str | None = None


class ListDocumentsResponse(BaseModel):
    documents: list[DocumentSummary] = Field(default_factory=list)


def _pages_map(active) -> Mapping[tuple[str, int], str]:
    pages = getattr(active, "pages", None)
    if pages is None and hasattr(active, "channels"):
        for _, sub, _ in active.channels:
            if hasattr(sub, "pages"):
                pages = sub.pages
                break
    return pages or {}


def _index_counts(active) -> tuple[int, int]:
    pages = _pages_map(active)
    docs = getattr(active, "documents", None)
    return len(docs or {}), len(pages)


def _default_index():
    config = load_config(os.getenv("RETRIEVAL_CONFIG"))
    channel = os.getenv("RETRIEVAL_CHANNEL") or str(config["default_channel"])

    dsn = os.getenv("DATABASE_URL", "").strip()
    if channel in PGVECTOR_CHANNELS:
        if not dsn:
            raise ValueError(f"{channel} requires DATABASE_URL")
        from .pg_vector import PgVectorSearch

        return PgVectorSearch(channel, dsn, config)

    if dsn:
        from .pg_store import load_from_postgres

        pages, documents = load_from_postgres(dsn)
        return build_channel(channel, pages, documents, config)

    corpus = os.getenv("RETRIEVAL_CORPUS")
    pages = load_pages_jsonl(Path(corpus)) if corpus else []

    manifest = Path(
        os.getenv("RETRIEVAL_MANIFEST", "data/manifests/documents.json")
    )
    documents = load_documents_manifest(manifest) if manifest.exists() else {}
    return build_channel(channel, pages, documents, config)


def create_app(index=None, loader: Callable[[], object] | None = None) -> FastAPI:
    """Build the app; tests inject an index, production reads the environment."""

    policy = AccessPolicy()
    index_loader = loader or _default_index
    dsn = os.getenv("DATABASE_URL", "").strip() if index is None and loader is None else ""

    @asynccontextmanager
    async def lifespan(_app: FastAPI):
        if not dsn:
            yield
            return
        stop = threading.Event()
        worker = threading.Thread(target=publisher.run, args=(stop,), daemon=True, name="publish-index")
        worker.start()
        try:
            yield
        finally:
            stop.set()
            worker.join(timeout=5)

    application = FastAPI(title="GroundedKB Retrieval", version="0.1.0", lifespan=lifespan)
    application.state.lock = threading.RLock()

    def swap(snapshot):
        with application.state.lock:
            application.state.index = snapshot

    publisher = Publisher(dsn, index_loader, swap)
    if index is None:
        publisher.refresh(force=True)
    else:
        swap(index)

    @application.middleware("http")
    async def request_id_middleware(request: Request, call_next):
        request_id = request.headers.get("X-Request-ID") or f"req_{uuid.uuid4().hex}"
        request.state.request_id = request_id
        response = await call_next(request)
        response.headers["X-Request-ID"] = request_id
        if request.url.path in {"/search", "/read", "/reload", "/documents/list"}:
            response.headers["Cache-Control"] = "private, no-store"
        return response

    @application.exception_handler(HTTPException)
    async def http_error(_request: Request, exc: HTTPException) -> JSONResponse:
        code = {
            401: "unauthorized", 403: "knowledge_base_forbidden", 404: "not_found", 503: "unavailable",
        }.get(exc.status_code, "invalid_request")
        return JSONResponse(
            status_code=exc.status_code,
            headers=exc.headers,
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

    @application.get("/readyz", tags=["system"])
    def readyz() -> dict[str, object]:
        dsn = os.getenv("DATABASE_URL", "").strip()
        if dsn:
            from .pg_store import ping_postgres

            try:
                ping_postgres(dsn)
            except Exception as exc:
                log.exception("PostgreSQL readiness check failed")
                raise HTTPException(status_code=503, detail="postgres unavailable") from exc
        with application.state.lock:
            current = application.state.index
        status = current.retrieval_status() if hasattr(current, "retrieval_status") else {}
        if policy.grants:
            status.pop("chunks", None)
            return {"status": "ready", "service": "retrieval", **status}
        docs_count, pages_count = _index_counts(current)
        return {
            "status": "ready",
            "service": "retrieval",
            "documents": docs_count,
            "pages": pages_count,
            **status,
        }

    @application.post("/reload", tags=["system"])
    def reload_index(request: Request) -> dict[str, object]:
        policy.authorize(request, write=True)
        try:
            rebuilt = publisher.refresh(force=True)
        except Exception as exc:
            log.exception("Retrieval reload failed")
            raise HTTPException(status_code=503, detail="retrieval reload failed") from exc
        if policy.grants:
            return {"status": "reloaded"}
        docs_count, pages_count = _index_counts(rebuilt)
        return {
            "status": "reloaded",
            "documents": docs_count,
            "pages": pages_count,
        }

    @application.post(
        "/search",
        response_model=SearchResponse,
        response_model_exclude_none=True,
        tags=["retrieval"],
    )
    def search(request: Request, body: SearchRequest) -> SearchResponse:
        access = policy.authorize(request)
        filters = access.filters(body.filters)
        with application.state.lock:
            current = application.state.index
        try:
            hits = current.search(
                body.query,
                top_k=body.top_k,
                filters=filters,
            )
        except ValueError as exc:
            raise HTTPException(status_code=400, detail=str(exc)) from exc
        except (EmbeddingError, PostgresError) as exc:
            log.exception("Semantic search failed")
            raise HTTPException(status_code=503, detail="semantic search unavailable") from exc
        documents = getattr(current, "documents", {}) or {}
        return SearchResponse(
            hits=[
                SearchHit(**hit.to_contract()) for hit in hits
                if access.can_read(hit.document_id, documents)
            ]
        )

    @application.post(
        "/read",
        response_model=ReadResponse,
        response_model_exclude_none=True,
        tags=["retrieval"],
    )
    def read_page(request: Request, body: ReadRequest) -> ReadResponse:
        access = policy.authorize(request)
        if (
            body.line_start is not None
            and body.line_end is not None
            and body.line_end < body.line_start
        ):
            raise HTTPException(
                status_code=400,
                detail="line_end must be >= line_start",
            )

        with application.state.lock:
            current = application.state.index
        documents = getattr(current, "documents", {}) or {}
        page_reader = getattr(current, "page_text", None)
        raw_page = ""
        if callable(page_reader) and access.can_read(body.document_id, documents):
            raw_page = page_reader(body.document_id, body.page)
        lines = page_lines(raw_page)
        if not lines:
            raise HTTPException(
                status_code=404,
                detail=f"page not found: {body.document_id} p.{body.page}",
            )

        total_lines = len(lines)
        start = body.line_start or 1
        end = min(body.line_end or total_lines, total_lines)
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
        meta = documents.get(body.document_id)
        return ReadResponse(
            document_id=body.document_id,
            page=body.page,
            line_start=start,
            line_end=end,
            total_lines=total_lines,
            text="\n".join(slice_lines),
            numbered_text=numbered,
            title=(meta.title or None) if meta is not None else None,
            category=(meta.category or None) if meta is not None else None,
            visibility=(meta.visibility or None) if meta is not None else None,
            lifecycle_status=(meta.lifecycle_status or None) if meta is not None else None,
            source_url=(meta.source_url or None) if meta is not None else None,
        )

    @application.post(
        "/documents/list",
        response_model=ListDocumentsResponse,
        response_model_exclude_none=True,
        tags=["retrieval"],
    )
    def list_documents(request: Request, body: ListDocumentsRequest) -> ListDocumentsResponse:
        access = policy.authorize(request)
        raw_filters = access.filters(body.filters)
        try:
            active_filters = normalize_filters(raw_filters)
        except ValueError as exc:
            raise HTTPException(status_code=400, detail=str(exc)) from exc

        with application.state.lock:
            current = application.state.index
        documents = getattr(current, "documents", {}) or {}
        pages = _pages_map(current)
        page_counts: dict[str, int] = {}
        for doc_id, _page_no in pages:
            page_counts[doc_id] = page_counts.get(doc_id, 0) + 1

        candidate_ids = sorted(set(documents) | set(page_counts))
        summaries: list[DocumentSummary] = []
        for doc_id in candidate_ids:
            if not access.can_read(doc_id, documents):
                continue
            if not matches_filters(doc_id, documents, active_filters):
                continue
            meta = documents.get(doc_id)
            if meta is None:
                summaries.append(
                    DocumentSummary(
                        document_id=doc_id,
                        page_count=page_counts.get(doc_id, 0),
                    )
                )
                continue
            summaries.append(
                DocumentSummary(
                    document_id=doc_id,
                    title=meta.title,
                    company=meta.company,
                    year=meta.year,
                    doc_type=meta.doc_type,
                    category=meta.category,
                    visibility=meta.visibility,
                    lifecycle_status=meta.lifecycle_status,
                    effective_date=meta.effective_date,
                    page_count=page_counts.get(doc_id, 0),
                    source_url=meta.source_url or None,
                )
            )
        return ListDocumentsResponse(documents=summaries)

    return application


app = create_app()
