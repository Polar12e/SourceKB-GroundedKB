"""BM25 retrieval over line-aware chunks."""

from __future__ import annotations

import math
from collections import Counter, defaultdict
from dataclasses import dataclass
from typing import Iterable, Mapping, Protocol

from core.retrieval.chunking import (
    CHUNK_OVERLAP,
    CHUNK_SIZE,
    Chunk,
    Page,
    chunk_pages,
)
from core.retrieval.documents import DEFAULT_KNOWLEDGE_BASE, DocumentMeta
from core.text import tokenize

from .filters import matches_filters, normalize_filters
from .windows import WINDOW_MAX_CHARS, WINDOW_RADIUS, window_for_lines

BM25_K1 = 1.5
BM25_B = 0.75


class QueryProfile(Protocol):
    """Domain hook for query expansion and page priors."""

    def expanded_terms(
        self,
        query: str,
        coverage: float | None = None,
    ) -> dict[str, float]:
        ...

    def page_prior(self, query: str, page_text: str) -> float:
        ...


@dataclass(frozen=True)
class SearchHit:
    """Chunk-level hit with a context window and the matched anchor.

    ``locator``/``text`` describe the surrounding window for display. ``anchor``
    and ``anchor_text`` identify the exact matched chunk, so evidence verifiers
    and chunk-level evaluation do not have to infer it from the window.
    """

    chunk_id: str
    document_id: str
    page: int
    line_start: int
    line_end: int
    text: str
    score: float
    matched_terms: tuple[str, ...] = ()
    channels: tuple[str, ...] = ("bm25",)
    anchor_start: int | None = None
    anchor_end: int | None = None
    anchor_text: str | None = None
    section: str | None = None
    source_url: str | None = None

    @property
    def channel(self) -> str:
        """Primary channel, kept for callers that only need one label."""

        return self.channels[0] if self.channels else "bm25"

    def to_contract(self) -> dict[str, object]:
        anchor_start = self.anchor_start if self.anchor_start is not None else self.line_start
        anchor_end = self.anchor_end if self.anchor_end is not None else self.line_end
        locator: dict[str, object] = {
            "page": self.page,
            "line_start": self.line_start,
            "line_end": self.line_end,
        }
        if self.section:
            locator["section"] = self.section
        payload: dict[str, object] = {
            "chunk_id": self.chunk_id,
            "document_id": self.document_id,
            "text": self.text,
            "locator": locator,
            "anchor": {
                "line_start": anchor_start,
                "line_end": anchor_end,
            },
            "anchor_text": self.anchor_text if self.anchor_text is not None else self.text,
            "channels": list(self.channels or ("bm25",)),
            "score": self.score,
            "matched_terms": list(self.matched_terms),
        }
        if self.source_url:
            payload["source_url"] = self.source_url
        return payload


class BM25Index:
    """BM25 baseline over chunks, aggregated to one best chunk per page."""

    def __init__(
        self,
        chunks: list[Chunk],
        pages: dict[tuple[str, int], str],
        *,
        k1: float = BM25_K1,
        b: float = BM25_B,
        profile: QueryProfile | None = None,
        domain_profiles: Mapping[str, QueryProfile] | None = None,
        documents: Mapping[str, DocumentMeta] | None = None,
        window_radius: int = WINDOW_RADIUS,
        window_max_chars: int = WINDOW_MAX_CHARS,
        channel_name: str = "bm25",
    ) -> None:
        if k1 < 0:
            raise ValueError("k1 must be >= 0")
        if not 0 <= b <= 1:
            raise ValueError("b must be between 0 and 1")
        self.chunks = chunks
        self.pages = pages
        self.k1 = k1
        self.b = b
        self.profile = profile
        self.domain_profiles = dict(domain_profiles or {})
        self.documents = dict(documents or {})
        self.window_radius = window_radius
        self.window_max_chars = window_max_chars
        self.channel_name = channel_name
        self.tokens = [tokenize(chunk.index_text or chunk.text) for chunk in chunks]
        self.term_counts = [Counter(tokens) for tokens in self.tokens]
        self.lengths = [len(tokens) for tokens in self.tokens]
        self._all_rows = range(len(chunks))
        self.avg_length, self.idf = self._statistics(self._all_rows)
        self._rows_by_scope: dict[str, list[int]] = defaultdict(list)
        for row, chunk in enumerate(chunks):
            document = self.documents.get(chunk.document_id)
            scope = document.knowledge_base_id if document else DEFAULT_KNOWLEDGE_BASE
            self._rows_by_scope[scope].append(row)
        self._stats_by_scope = {
            scope: self._statistics(rows)
            for scope, rows in self._rows_by_scope.items()
        }

    def _statistics(self, rows: range | list[int]) -> tuple[float, dict[str, float]]:
        document_frequency: Counter[str] = Counter()
        for row in rows:
            document_frequency.update(self.term_counts[row].keys())
        total = len(rows)
        avg_length = sum(self.lengths[row] for row in rows) / total if total else 0.0
        return avg_length, {
            term: math.log(1 + (total - frequency + 0.5) / (frequency + 0.5))
            for term, frequency in document_frequency.items()
        }

    def idf_for(self, filters: Mapping[str, str] | None = None) -> dict[str, float]:
        if filters and "knowledge_base_id" in filters:
            return self._stats_by_scope.get(filters["knowledge_base_id"], (0.0, {}))[1]
        return self.idf

    @classmethod
    def from_pages(
        cls,
        pages: Iterable[Page],
        *,
        size: int = CHUNK_SIZE,
        overlap: int = CHUNK_OVERLAP,
        k1: float = BM25_K1,
        b: float = BM25_B,
        profile: QueryProfile | None = None,
        domain_profiles: Mapping[str, QueryProfile] | None = None,
        documents: Mapping[str, DocumentMeta] | None = None,
        window_radius: int = WINDOW_RADIUS,
        window_max_chars: int = WINDOW_MAX_CHARS,
        channel_name: str = "bm25",
        chunk_strategy: str = "page_lines",
    ) -> BM25Index:
        page_list = list(pages)
        page_text: dict[tuple[str, int], str] = {}
        for page in page_list:
            key = (page.document_id, page.page)
            if key in page_text:
                raise ValueError(f"duplicate page: {page.document_id} page {page.page}")
            page_text[key] = page.text
        return cls(
            chunk_pages(
                page_list,
                size=size,
                overlap=overlap,
                strategy=chunk_strategy,
                documents=documents,
            ),
            page_text,
            k1=k1,
            b=b,
            profile=profile,
            domain_profiles=domain_profiles,
            documents=documents,
            window_radius=window_radius,
            window_max_chars=window_max_chars,
            channel_name=channel_name,
        )

    def page_text(self, document_id: str, page: int) -> str:
        return self.pages.get((document_id, page), "")

    def coverage(self, query: str, filters: Mapping[str, str] | None = None) -> float:
        """Share of query tokens that exist somewhere in the corpus."""

        terms = set(tokenize(query))
        if not terms:
            return 0.0
        idf = self.idf_for(filters)
        return sum(1 for term in terms if term in idf) / len(terms)

    def _profiles_for_query(self, filters: Mapping[str, str] | None = None) -> list[QueryProfile]:
        if filters and self.domain_profiles:
            for field in ("category", "doc_type"):
                val = str(filters.get(field, "")).strip().lower()
                if val and val in self.domain_profiles:
                    return [self.domain_profiles[val]]
            if str(filters.get("category", "")).strip() or str(filters.get("doc_type", "")).strip():
                return [self.profile] if self.profile is not None else []
        profiles: list[QueryProfile] = []
        if self.profile is not None:
            profiles.append(self.profile)
        seen_ids = {id(p) for p in profiles}
        for profile in self.domain_profiles.values():
            if id(profile) not in seen_ids:
                profiles.append(profile)
                seen_ids.add(id(profile))
        return profiles

    def _profile_for_document(self, document_id: str) -> QueryProfile | None:
        meta = self.documents.get(document_id)
        if meta is not None and self.domain_profiles:
            for key in (meta.category.lower(), meta.doc_type.lower()):
                if key and key in self.domain_profiles:
                    return self.domain_profiles[key]
        return self.profile

    def weighted_terms(self, query: str, filters: Mapping[str, str] | None = None) -> dict[str, float]:
        weights: dict[str, float] = {term: 1.0 for term in tokenize(query)}
        cov = self.coverage(query, filters)
        for profile in self._profiles_for_query(filters):
            for term, weight in profile.expanded_terms(query, coverage=cov).items():
                weights[term] = max(weights.get(term, 0.0), weight)
        return weights

    def search(
        self,
        query: str,
        top_k: int = 5,
        filters: Mapping[str, str] | None = None,
    ) -> list[SearchHit]:
        if top_k <= 0:
            return []

        active_filters = normalize_filters(filters)
        if not query.strip() or not self.chunks:
            return []

        weights = self.weighted_terms(query, active_filters)
        if not weights:
            return []

        scored: list[tuple[float, int]] = []
        scope = active_filters.get("knowledge_base_id")
        rows = self._all_rows if scope is None else self._rows_by_scope.get(scope, [])
        average_length = self.avg_length if scope is None else self._stats_by_scope.get(scope, (0.0, {}))[0]
        average_length = average_length or 1.0
        idf = self.idf_for(active_filters)
        for index in rows:
            counts = self.term_counts[index]
            if not matches_filters(self.chunks[index].document_id, self.documents, active_filters):
                continue
            score = 0.0
            for term, weight in weights.items():
                frequency = counts.get(term)
                if not frequency:
                    continue
                denominator = frequency + self.k1 * (
                    1 - self.b + self.b * self.lengths[index] / average_length
                )
                score += (
                    weight
                    * idf.get(term, 0.0)
                    * frequency
                    * (self.k1 + 1)
                    / denominator
                )
            if score > 0:
                scored.append((score, index))

        # Rank chunks, not pages. Page/document grouping happens in the
        # response layer; collapsing here would hide same-page evidence and
        # make multi-channel votes impossible to accumulate.
        ranked: list[tuple[float, int]] = []
        for score, index in scored:
            chunk = self.chunks[index]
            doc_profile = self._profile_for_document(chunk.document_id)
            if doc_profile is not None:
                prior = doc_profile.page_prior(
                    query, self.page_text(chunk.document_id, chunk.page)
                )
                if prior:
                    # Scale-independent prior: the config value is alpha, not a
                    # raw BM25 offset. A flat +18 becomes unstable as corpus
                    # size/IDF changes.
                    score *= 1.0 + prior
            ranked.append((score, index))

        ranked.sort(
            key=lambda item: (
                -item[0],
                self.chunks[item[1]].document_id,
                self.chunks[item[1]].page,
                self.chunks[item[1]].index,
            )
        )

        hits: list[SearchHit] = []
        for score, index in ranked[:top_k]:
            chunk = self.chunks[index]
            window = window_for_lines(
                self.page_text(chunk.document_id, chunk.page),
                chunk.line_start,
                chunk.line_end,
                fallback_text=chunk.text,
                radius=self.window_radius,
                max_chars=self.window_max_chars,
            )
            chunk_terms = set(self.tokens[index])
            matched = tuple(term for term in weights if term in chunk_terms)
            meta = self.documents.get(chunk.document_id)
            hits.append(
                SearchHit(
                    chunk_id=chunk.chunk_id,
                    document_id=chunk.document_id,
                    page=chunk.page,
                    line_start=window.line_start,
                    line_end=window.line_end,
                    text=window.text,
                    anchor_start=chunk.line_start,
                    anchor_end=chunk.line_end,
                    anchor_text=chunk.text,
                    section=chunk.section,
                    source_url=(meta.source_url or None) if meta is not None else None,
                    score=score,
                    matched_terms=matched,
                    channels=(self.channel_name,),
                )
            )
        return hits
