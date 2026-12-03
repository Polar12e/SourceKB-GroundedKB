"""PostgreSQL (+ pgvector) corpus & metadata loader for the retrieval worker."""

from __future__ import annotations

from collections.abc import Sequence
from contextlib import nullcontext

import numpy as np
import psycopg
from pgvector.psycopg import register_vector

from core.retrieval.chunking import Chunk, Page
from core.retrieval.documents import DocumentMeta


def ping_postgres(dsn: str) -> None:
    with psycopg.connect(dsn, connect_timeout=5) as conn:
        with conn.cursor() as cur:
            cur.execute("SELECT 1")
            cur.fetchone()


def load_from_postgres(
    dsn: str, *, connection: psycopg.Connection | None = None,
) -> tuple[list[Page], dict[str, DocumentMeta]]:
    """Load all ready documents and pages from PostgreSQL."""

    documents: dict[str, DocumentMeta] = {}
    pages: list[Page] = []

    with (nullcontext(connection) if connection is not None else psycopg.connect(dsn, connect_timeout=5)) as conn:
        if connection is None:
            conn.execute("SET TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY")
        with conn.cursor() as cur:
            cur.execute(
                """
                SELECT document_id, company, year, doc_type, title,
                       category, visibility, lifecycle_status, effective_date,
                       source_url, knowledge_base_id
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
                    knowledge_base_id=row[10],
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


def load_ready_chunks(conn: psycopg.Connection) -> list[Chunk]:
    return [
        Chunk(
            chunk_id=chunk_id, document_id=document_id, page=page, index=index,
            text=text, line_start=start, line_end=end, section=section or None,
            index_text=index_text or text,
        )
        for chunk_id, document_id, page, index, text, start, end, section, index_text
        in conn.execute("""
            SELECT c.chunk_id, c.document_id, c.page, c.chunk_index, c.text,
                   c.line_start, c.line_end, c.section, c.index_text
            FROM document_chunks c
            JOIN documents d USING (document_id)
            WHERE d.status = 'ready'
            ORDER BY c.document_id, c.page, c.chunk_index
        """)
    ]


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
