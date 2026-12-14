#!/usr/bin/env python3
"""Seed PostgreSQL documents/pages/chunks from local JSONL corpus and manifest."""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import sys
from pathlib import Path

import psycopg

ROOT = Path(__file__).resolve().parents[1]
if str(ROOT) not in sys.path:
    sys.path.insert(0, str(ROOT))

from core.retrieval.chunking import chunk_pages, line_char_spans  # noqa: E402
from core.retrieval.config import load_config  # noqa: E402
from core.retrieval.corpus import load_pages_jsonl  # noqa: E402
from core.retrieval.documents import DEFAULT_KNOWLEDGE_BASE, load_documents_manifest  # noqa: E402


def _manifest_extra(path: Path) -> dict[str, dict]:
    if not path.exists():
        return {}
    entries = json.loads(path.read_text(encoding="utf-8"))
    if not isinstance(entries, list):
        return {}
    return {str(item["document_id"]): item for item in entries if "document_id" in item}


def seed(
    dsn: str,
    corpus_path: Path,
    manifest_path: Path,
    *,
    pdf_container_dir: str = "/data/private/pdfs",
    with_vectors: bool = False,
) -> tuple[int, int, int]:
    pages = load_pages_jsonl(corpus_path)
    documents = load_documents_manifest(manifest_path) if manifest_path.exists() else {}
    raw_manifest = _manifest_extra(manifest_path)
    config = load_config()
    chunking = config.get("chunking", {})
    chunks = chunk_pages(
        pages,
        size=int(chunking.get("size", 360)),
        overlap=int(chunking.get("overlap", 80)),
        strategy=str(chunking.get("strategy", "auto")),
        documents=documents,
    )

    pages_by_doc: dict[str, list] = {}
    for page in pages:
        pages_by_doc.setdefault(page.document_id, []).append(page)

    local_pdf_dir = ROOT / "data" / "private" / "pdfs"

    with psycopg.connect(dsn, connect_timeout=10) as conn:
        with conn.cursor() as cur:
            for doc_id, doc_pages in pages_by_doc.items():
                meta = documents.get(doc_id)
                raw = raw_manifest.get(doc_id, {})
                raw_source_file = str(raw.get("source_file", "")).strip()
                resolved_source_file = corpus_path.name
                if raw_source_file and (local_pdf_dir / raw_source_file).exists():
                    resolved_source_file = f"{pdf_container_dir.rstrip('/')}/{raw_source_file}"

                raw_sha = str(raw.get("sha256", "")).strip().lower()
                if len(raw_sha) != 64:
                    digest = hashlib.sha256(f"{doc_id}:{len(doc_pages)}".encode("utf-8")).hexdigest()
                    raw_sha = digest

                cur.execute(
                    """
                    INSERT INTO documents (
                        document_id, source, title, company, year, doc_type,
                        category, visibility, lifecycle_status, effective_date,
                        source_file, source_url, sha256, page_count, knowledge_base_id, status
                    ) VALUES (%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,'ready')
                    ON CONFLICT (document_id) DO UPDATE SET
                        title = EXCLUDED.title,
                        company = EXCLUDED.company,
                        year = EXCLUDED.year,
                        doc_type = EXCLUDED.doc_type,
                        category = EXCLUDED.category,
                        visibility = EXCLUDED.visibility,
                        lifecycle_status = EXCLUDED.lifecycle_status,
                        effective_date = EXCLUDED.effective_date,
                        source_file = EXCLUDED.source_file,
                        source_url = EXCLUDED.source_url,
                        sha256 = EXCLUDED.sha256,
                        page_count = EXCLUDED.page_count,
                        status = 'ready', current_job_id = '', index_status = 'pending',
                        index_attempts = 0, index_error = '', indexed_at = NULL,
                        updated_at = now()
                    WHERE documents.knowledge_base_id = EXCLUDED.knowledge_base_id
                    """,
                    (
                        doc_id,
                        "upload",
                        meta.title if meta and meta.title else doc_id,
                        meta.company if meta else "",
                        meta.year if meta else 0,
                        meta.doc_type if meta else "",
                        meta.category if meta else "",
                        meta.visibility if meta else "",
                        meta.lifecycle_status or "active" if meta else "active",
                        meta.effective_date if meta else "",
                        resolved_source_file,
                        meta.source_url if meta else "",
                        raw_sha,
                        len(doc_pages),
                        meta.knowledge_base_id if meta else DEFAULT_KNOWLEDGE_BASE,
                    ),
                )
                if cur.rowcount == 0:
                    raise ValueError(f"document ID is unavailable for this knowledge base: {doc_id}")
            for doc_id in pages_by_doc:
                cur.execute("DELETE FROM document_chunks WHERE document_id = %s", (doc_id,))
                cur.execute("DELETE FROM document_pages WHERE document_id = %s", (doc_id,))

            page_rows = []
            for p in pages:
                char_map = line_char_spans(p.text)
                anchors = [
                    {"line": line_no, "char_start": cs, "char_end": ce}
                    for line_no, (cs, ce) in sorted(char_map.items())
                ]
                page_rows.append((p.document_id, p.page, p.text, json.dumps(anchors)))

            cur.executemany(
                "INSERT INTO document_pages (document_id, page, text, source_anchors) VALUES (%s, %s, %s, %s::jsonb)",
                page_rows,
            )
            cur.executemany(
                """
                INSERT INTO document_chunks (
                    chunk_id, document_id, page, chunk_index, line_start, line_end,
                    char_start, char_end, section, text, index_text
                ) VALUES (%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s)
                """,
                [
                    (
                        c.chunk_id,
                        c.document_id,
                        c.page,
                        c.index,
                        c.line_start,
                        c.line_end,
                        c.char_start,
                        c.char_end,
                        c.section or "",
                        c.text,
                        c.index_text or c.text,
                    )
                    for c in chunks
                ],
            )
        conn.commit()

    if with_vectors and chunks:
        from workers.embedding.embedding import embed_documents
        from core.text import tokenize
        from workers.retrieval.pg_store import store_chunk_vectors
        from workers.retrieval.pipeline import create_embedder

        embedder = create_embedder(config.get("channels", {}).get("dense", {}))
        texts = [c.index_text or c.text for c in chunks]
        vectors = embed_documents(texts, embedder, fit_on=[tokenize(t) for t in texts])
        store_chunk_vectors(dsn, [c.chunk_id for c in chunks], vectors)

    return len(pages_by_doc), len(pages), len(chunks)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--dsn", default=os.getenv("DATABASE_URL", ""))
    parser.add_argument("--corpus", type=Path, default=ROOT / "eval" / "fixtures" / "enterprise_pages.jsonl")
    parser.add_argument("--manifest", type=Path, default=ROOT / "eval" / "fixtures" / "enterprise_documents.json")
    parser.add_argument("--with-vectors", action="store_true")
    args = parser.parse_args()
    if not args.dsn:
        raise SystemExit("DATABASE_URL / --dsn is required")
    if not args.manifest.exists():
        print(f"warning: manifest not found at {args.manifest}; seeding minimal metadata", file=sys.stderr)
    docs_n, pages_n, chunks_n = seed(
        args.dsn,
        args.corpus,
        args.manifest,
        with_vectors=args.with_vectors,
    )
    print(f"seeded postgres: {docs_n} documents, {pages_n} pages, {chunks_n} chunks")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
