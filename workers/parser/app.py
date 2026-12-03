"""FastAPI parser worker for PDF, Markdown, and plain-text documents."""

from __future__ import annotations

import uuid
from pathlib import Path

from fastapi import FastAPI, File, Form, HTTPException, Request, UploadFile
from fastapi.responses import JSONResponse

from workers.retrieval.chunking import CHUNK_OVERLAP, CHUNK_SIZE, Page, chunk_pages
from workers.retrieval.config import load_config
from workers.retrieval.documents import DocumentMeta

from .clean import extract_pdf_pages_with_anchors, extract_text_pages_with_anchors
from .extract_markdown import PAGE_BREAK_PATTERN

SUPPORTED_EXTENSIONS = frozenset({".pdf", ".md", ".markdown", ".txt"})
MAX_UPLOAD_BYTES = 50 * 1024 * 1024


def create_app() -> FastAPI:
    application = FastAPI(title="GroundedKB Parser", version="0.1.0")

    @application.middleware("http")
    async def request_id_middleware(request: Request, call_next):
        request_id = request.headers.get("X-Request-ID") or f"req_{uuid.uuid4().hex}"
        response = await call_next(request)
        response.headers["X-Request-ID"] = request_id
        return response

    @application.exception_handler(HTTPException)
    async def http_error(_request: Request, exc: HTTPException) -> JSONResponse:
        return JSONResponse(
            status_code=exc.status_code,
            content={"error": {"code": "invalid_request", "message": str(exc.detail)}},
        )

    @application.get("/healthz", tags=["system"])
    def healthz() -> dict[str, str]:
        return {"status": "ok", "service": "parser"}

    @application.post("/parse", tags=["parser"])
    async def parse_document(
        file: UploadFile = File(...),
        document_id: str = Form("document"),
        category: str = Form(""),
        doc_type: str = Form(""),
    ) -> dict[str, object]:
        filename = Path(file.filename or "upload.txt").name
        suffix = Path(filename).suffix.lower()
        if suffix not in SUPPORTED_EXTENSIONS:
            raise HTTPException(
                status_code=400,
                detail=f"unsupported file type {suffix or '<none>'}; supported: {sorted(SUPPORTED_EXTENSIONS)}",
            )

        data = await file.read()
        if not data:
            raise HTTPException(status_code=400, detail="uploaded file is empty")
        if len(data) > MAX_UPLOAD_BYTES:
            raise HTTPException(status_code=400, detail="uploaded file exceeds 50MB limit")

        if suffix == ".pdf":
            parsed_pages = extract_pdf_pages_with_anchors(data)
        else:
            try:
                decoded = data.decode("utf-8")
            except UnicodeDecodeError as exc:
                raise HTTPException(status_code=400, detail="text file must be valid UTF-8") from exc
            parsed_pages = extract_text_pages_with_anchors(decoded, PAGE_BREAK_PATTERN)

        if not parsed_pages or not any(str(item.get("text", "")).strip() for item in parsed_pages):
            raise HTTPException(status_code=400, detail="no readable content extracted from file")

        try:
            config = load_config()
            chunking = config.get("chunking", {})
            strategy = str(chunking.get("strategy", "auto"))
            size = int(chunking.get("size", CHUNK_SIZE))
            overlap = int(chunking.get("overlap", CHUNK_OVERLAP))
        except Exception:
            strategy, size, overlap = "auto", CHUNK_SIZE, CHUNK_OVERLAP

        anchors_by_page = {
            int(item["page"]): {
                int(anchor["line"]): anchor
                for anchor in item.get("source_anchors", [])
            }
            for item in parsed_pages
        }

        pages = [
            Page(document_id=document_id, page=int(item["page"]), text=str(item["text"]))
            for item in parsed_pages
        ]
        documents = {
            document_id: DocumentMeta(
                document_id=document_id,
                doc_type=doc_type,
                category=category,
            )
        }
        chunks = chunk_pages(
            pages,
            size=size,
            overlap=overlap,
            strategy=strategy,
            documents=documents,
        )

        chunk_payloads = []
        for chunk in chunks:
            page_anchors = anchors_by_page.get(chunk.page, {})
            bboxes = [
                page_anchors[line_no]["bbox"]
                for line_no in range(chunk.line_start, chunk.line_end + 1)
                if line_no in page_anchors and "bbox" in page_anchors[line_no]
            ]
            chunk_payloads.append(
                {
                    "chunk_id": chunk.chunk_id,
                    "page": chunk.page,
                    "index": chunk.index,
                    "line_start": chunk.line_start,
                    "line_end": chunk.line_end,
                    "char_start": chunk.char_start,
                    "char_end": chunk.char_end,
                    "section": chunk.section or "",
                    "text": chunk.text,
                    "index_text": chunk.index_text or chunk.text,
                    "bboxes": bboxes,
                }
            )

        return {
            "document_id": document_id,
            "page_count": len(parsed_pages),
            "pages": parsed_pages,
            "chunks": chunk_payloads,
        }

    return application


app = create_app()
