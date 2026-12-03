"""PostgreSQL (+ pgvector) corpus & metadata loader for the retrieval worker."""

from __future__ import annotations

from collections.abc import Sequence

import numpy as np
import psycopg
from pgvector.psycopg import register_vector

from .chunking import Page
from .documents import DocumentMeta


def ping_postgres(dsn: str) -> None:
    with psycopg.connect(dsn, connect_timeout=5) as conn:
        with conn.cursor() as cur:
            cur.execute("SELECT 1")
            cur.fetchone()


def load_from_postgres(dsn: str) -> tuple[list[Page], dict[str, DocumentMeta]]:
    """Load all ready documents and pages from PostgreSQL."""

    documents: dict[str, DocumentMeta] = {}
    pages: list[Page] = []

    with psycopg.connect(dsn, connect_timeout=5) as conn:
        with conn.cursor() as cur:
            cur.execute(
                """
                SELECT document_id, company, year, doc_type, title,
                       category, visibility, lifecycle_status, effective_date,
                       source_url
                FROM documents
                WHERE status = 'ready'
                ORDER BY document_id
                """
            )
            for row in cur.fetchall():
                doc_id = str(row[0])
                documents[doc_id] = DocumentMeta(
                    document_id=doc_id,
                    company=str(row[1] or ""),
                    year=int(row[2] or 0),
                    doc_type=str(row[3] or ""),
                    title=str(row[4] or ""),
                    text_quality="high",
                    category=str(row[5] or ""),
                    visibility=str(row[6] or ""),
                    lifecycle_status=str(row[7] or ""),
                    effective_date=str(row[8] or ""),
                    source_url=str(row[9] or ""),
                )

            cur.execute(
                """
                SELECT p.document_id, p.page, p.text
                FROM document_pages p
                JOIN documents d ON d.document_id = p.document_id
                WHERE d.status = 'ready'
                ORDER BY p.document_id, p.page
                """
            )
            for doc_id, page_no, text in cur.fetchall():
                pages.append(Page(document_id=str(doc_id), page=int(page_no), text=str(text)))

    return pages, documents


def store_chunk_vectors(
    dsn: str,
    chunk_ids: Sequence[str],
    vectors: np.ndarray,
) -> int:
    """Persist chunk embedding vectors into document_chunks.embedding (pgvector)."""

    if len(chunk_ids) == 0:
        return 0
    if len(chunk_ids) != vectors.shape[0]:
        raise ValueError("chunk_ids and vectors length mismatch")

    with psycopg.connect(dsn, connect_timeout=5) as conn:
        register_vector(conn)
        with conn.cursor() as cur:
            rows = [
                (vectors[index].astype(np.float32), chunk_id)
                for index, chunk_id in enumerate(chunk_ids)
            ]
            cur.executemany(
                "UPDATE document_chunks SET embedding = %s WHERE chunk_id = %s",
                rows,
            )
        conn.commit()
    return len(chunk_ids)
