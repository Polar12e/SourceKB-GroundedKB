"""Pretrained cosine ANN and hybrid reranking over stored document chunks."""

from __future__ import annotations

import hashlib
import json
import logging
from dataclasses import replace

import psycopg
from pgvector.psycopg import register_vector
from psycopg import sql

from core.text import tokenize
from workers.embedding.embedding import OpenAICompatibleEmbedder

from .filters import matches_filters, normalize_filters
from .fusion import HybridIndex
from .index import BM25Index, SearchHit
from .pg_store import load_from_postgres, load_ready_chunks
from .pipeline import build_channel, create_embedder
from .windows import window_for_lines

log = logging.getLogger(__name__)

_CREATE_EMBEDDINGS = """
    CREATE TABLE IF NOT EXISTS document_chunk_embeddings (
        embedding_key text NOT NULL,
        chunk_id text NOT NULL REFERENCES document_chunks (chunk_id) ON DELETE CASCADE,
        document_id text NOT NULL,
        input_hash text NOT NULL,
        embedding vector NOT NULL,
        PRIMARY KEY (embedding_key, chunk_id)
    )
"""

_TEXT = "COALESCE(NULLIF(c.index_text, ''), c.text)"
_TEXT_HASH = f"encode(sha256(convert_to({_TEXT}, 'UTF8')), 'hex')"


class PgVectorIndex:
    def __init__(self, dsn: str, settings: dict):
        self.dsn = dsn
        embedder = create_embedder(settings)
        if not isinstance(embedder, OpenAICompatibleEmbedder) or not 1 <= embedder.dim <= 2000:
            raise ValueError("pgvector HNSW requires a pretrained API embedder with 1–2000 dimensions")
        self.embedder = embedder
        self.query_prefix = settings["query_prefix"]
        self.passage_prefix = settings["passage_prefix"]
        self.min_similarity = settings["min_similarity"]
        revision = settings["model_revision"]
        model_identity = [embedder.model, revision] if revision else [embedder.cache_identity]
        identity = [model_identity, embedder.dim, self.passage_prefix]
        self.key = hashlib.sha256(json.dumps(identity).encode()).hexdigest()
        self.index_name = f"chunk_hnsw_{self.key[:20]}"
        self.embedding = sql.SQL("embedding::vector({})").format(sql.Literal(embedder.dim))
        self.model_filter = sql.SQL("embedding_key = {}").format(sql.Literal(self.key))

    def backfill(self) -> int:
        """Commit each batch so an interrupted or failed backfill can resume."""
        with psycopg.connect(self.dsn, connect_timeout=5, autocommit=True) as conn:
            # Coordinate concurrent reloads and first-time DDL across workers.
            conn.execute("SELECT pg_advisory_lock(401825940167670510)")
            conn.execute(_CREATE_EMBEDDINGS)
            conn.execute("""
                CREATE INDEX IF NOT EXISTS idx_document_chunk_embeddings_chunk
                ON document_chunk_embeddings (chunk_id)
            """)
            register_vector(conn)
            missing = conn.execute(f"""
                SELECT c.chunk_id, {_TEXT}, {_TEXT_HASH}
                FROM document_chunks c
                JOIN documents d USING (document_id)
                LEFT JOIN document_chunk_embeddings e
                    ON e.chunk_id = c.chunk_id AND e.embedding_key = %s
                WHERE d.status = 'ready' AND e.input_hash IS DISTINCT FROM {_TEXT_HASH}
                ORDER BY c.chunk_id
            """, (self.key,)).fetchall()
            batch_size = self.embedder.batch_size
            if missing:
                log.info("Embedding %d PostgreSQL chunks with %s", len(missing), self.embedder.model)
            for start in range(0, len(missing), batch_size):
                batch = missing[start:start + batch_size]
                vectors = self.embedder.encode([self.passage_prefix + text for _, text, _ in batch])
                with conn.transaction(), conn.cursor() as cur:
                    cur.executemany(f"""
                        INSERT INTO document_chunk_embeddings
                            (embedding_key, chunk_id, document_id, input_hash, embedding)
                        SELECT %s, c.chunk_id, c.document_id, %s, %s
                        FROM document_chunks c
                        WHERE c.chunk_id = %s AND {_TEXT_HASH} = %s
                        FOR SHARE OF c
                        ON CONFLICT (embedding_key, chunk_id) DO UPDATE
                        SET input_hash = EXCLUDED.input_hash, embedding = EXCLUDED.embedding
                    """, [
                        (self.key, digest, vector, chunk_id, digest)
                        for (chunk_id, _, digest), vector in zip(batch, vectors, strict=True)
                    ])
                if (start // batch_size + 1) % 25 == 0:
                    log.info("Embedded %d/%d chunks", start + len(batch), len(missing))
            conn.execute(sql.SQL("""
                CREATE INDEX IF NOT EXISTS {} ON document_chunk_embeddings
                USING hnsw (({}) vector_cosine_ops)
                WHERE {}
            """).format(sql.Identifier(self.index_name), self.embedding, self.model_filter))
            if missing:
                conn.execute("ANALYZE document_chunk_embeddings")
        return len(missing)

    def attach(self, lexical: BM25Index) -> None:
        self.chunks = {chunk.chunk_id: chunk for chunk in lexical.chunks}
        self.input_hashes = {
            chunk.chunk_id: hashlib.sha256((chunk.index_text or chunk.text).encode()).hexdigest()
            for chunk in lexical.chunks
        }
        self.pages = lexical.pages
        self.documents = lexical.documents
        self.window_radius = lexical.window_radius
        self.window_max_chars = lexical.window_max_chars

    def page_text(self, document_id: str, page: int) -> str:
        return self.pages.get((document_id, page), "")

    def nearest(
        self, query: str, document_ids: list[str], limit: int, *,
        explain: bool = False, knowledge_base_id: str | None = None,
    ) -> list:
        vector = self.embedder.encode([self.query_prefix + query])[0]
        statement = sql.SQL("""
            SELECT chunk_id, {embedding} <=> %s::vector AS distance, input_hash
            FROM document_chunk_embeddings
            WHERE {model_filter} AND document_id = ANY(%s)
              AND EXISTS (
                  SELECT FROM documents d
                  WHERE d.document_id = document_chunk_embeddings.document_id AND d.status = 'ready'
                    AND (%s::text IS NULL OR d.knowledge_base_id = %s)
              )
            ORDER BY distance
            LIMIT %s
        """).format(embedding=self.embedding, model_filter=self.model_filter)
        if explain:
            statement = sql.SQL("EXPLAIN (ANALYZE, COSTS OFF, FORMAT JSON) ") + statement
        with psycopg.connect(self.dsn, connect_timeout=5) as conn:
            register_vector(conn)
            # Keep the partial HNSW path on small corpora and continue the scan
            # after filter rejections. These settings apply only to this query.
            conn.execute("SET LOCAL enable_seqscan = off")
            conn.execute("SET LOCAL enable_sort = off")
            conn.execute("SET LOCAL hnsw.iterative_scan = 'strict_order'")
            params = (vector, document_ids, knowledge_base_id, knowledge_base_id, limit)
            return conn.execute(statement, params).fetchall()

    def search(self, query: str, top_k: int = 5, filters=None) -> list[SearchHit]:
        active_filters = normalize_filters(filters)
        document_ids = [
            doc_id for doc_id in self.documents
            if matches_filters(doc_id, self.documents, active_filters)
        ]
        if top_k <= 0 or not query.strip() or not document_ids or not self.chunks:
            return []
        query_terms = tuple(dict.fromkeys(tokenize(query)))
        hits = []
        for chunk_id, distance, input_hash in self.nearest(
            query, document_ids, top_k, knowledge_base_id=active_filters.get("knowledge_base_id"),
        ):
            score = 1.0 - distance
            if input_hash != self.input_hashes.get(chunk_id) or score < self.min_similarity:
                continue
            chunk = self.chunks[chunk_id]
            window = window_for_lines(
                self.page_text(chunk.document_id, chunk.page), chunk.line_start, chunk.line_end,
                fallback_text=chunk.text, radius=self.window_radius, max_chars=self.window_max_chars,
            )
            terms = set(tokenize(chunk.index_text or chunk.text))
            hits.append(SearchHit(
                chunk_id=chunk.chunk_id, document_id=chunk.document_id, page=chunk.page,
                line_start=window.line_start, line_end=window.line_end, text=window.text,
                anchor_start=chunk.line_start, anchor_end=chunk.line_end, anchor_text=chunk.text,
                section=chunk.section, source_url=self.documents[chunk.document_id].source_url or None,
                score=score, matched_terms=tuple(term for term in query_terms if term in terms),
                channels=("pgvector",),
            ))
        return sorted(hits, key=lambda hit: (-hit.score, hit.chunk_id))


class PgVectorSearch:
    def __init__(self, mode: str, dsn: str, config: dict):
        self.mode = mode
        self.settings = config["pgvector"]
        self.dense = PgVectorIndex(dsn, self.settings)
        with psycopg.connect(dsn, connect_timeout=5) as conn:
            conn.execute("SET TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY")
            pages, self.documents = load_from_postgres(dsn, connection=conn)
            chunks = load_ready_chunks(conn)
        self.lexical = build_channel("expanded", pages, self.documents, config, stored_chunks=chunks)
        self.pages = self.lexical.pages
        self.dense.attach(self.lexical)
        self.dense.backfill()
        rrf = config["rrf"]
        self.hybrid = HybridIndex(
            [("expanded", self.lexical, 1.0), ("pgvector", self.dense, self.settings["dense_weight"])],
            k=self.settings["rrf_k"], depth=rrf["depth"],
        )

    def page_text(self, document_id: str, page: int) -> str:
        return self.lexical.page_text(document_id, page)

    def search(self, query: str, top_k: int = 5, filters=None) -> list[SearchHit]:
        if self.mode == "pgvector":
            return self.dense.search(query, top_k, filters)
        if self.mode == "pgvector-hybrid" or top_k <= 0:
            return self.hybrid.search(query, top_k, filters)

        # Give anchors that cover rare query terms a bounded boost after RRF.
        depth = max(top_k, self.hybrid.depth)
        lexical_hits = self.lexical.search(query, depth, filters)
        lexical_ids = {hit.chunk_id for hit in lexical_hits}
        dense_hits = [
            hit for hit in self.dense.search(query, depth, filters)
            if hit.chunk_id in lexical_ids or hit.score >= self.settings["semantic_only_similarity"]
        ]
        hits = self.hybrid.fuse(
            [("expanded", 1.0, lexical_hits), ("pgvector", self.settings["dense_weight"], dense_hits)],
            depth,
        )
        idf = self.lexical.idf_for(filters)
        weights = {
            term: weight * idf.get(term, 0.0)
            for term, weight in self.lexical.weighted_terms(query, filters).items()
        }
        total_weight = sum(weights.values()) or 1.0
        reranked = []
        for hit in hits:
            chunk = self.dense.chunks[hit.chunk_id]
            terms = set(tokenize(chunk.index_text or chunk.text))
            coverage = sum(weight for term, weight in weights.items() if term in terms) / total_weight
            score = hit.score * (1 + self.settings["rerank_weight"] * coverage)
            reranked.append(replace(hit, score=score, channels=(*hit.channels, "rerank")))
        return sorted(reranked, key=lambda hit: -hit.score)[:top_k]

    def retrieval_status(self) -> dict:
        return {
            "channel": self.mode,
            "embedding_model": self.dense.embedder.model,
            "embedding_dim": self.dense.embedder.dim,
            "embedding_revision": self.settings["model_revision"],
            "hnsw_index": self.dense.index_name,
            "chunks": len(self.dense.chunks),
        }
