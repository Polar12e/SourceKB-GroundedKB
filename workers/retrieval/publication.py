"""Publish durable document revisions only after their search snapshot is active."""

from __future__ import annotations

import logging
import threading
from collections.abc import Callable
from typing import Any

import psycopg

log = logging.getLogger(__name__)


def pending(dsn: str) -> list[tuple]:
    with psycopg.connect(dsn, connect_timeout=5) as conn:
        return conn.execute("""
            SELECT document_id, current_job_id, updated_at
            FROM documents
            WHERE status = 'ready' AND index_status IN ('pending', 'retrying')
        """).fetchall()


def record(dsn: str, revisions: list[tuple], *, failed: bool) -> None:
    # A concurrent replacement or seed import must await its own snapshot.
    with psycopg.connect(dsn, connect_timeout=5) as conn, conn.cursor() as cursor:
        cursor.executemany("""
            UPDATE documents
            SET index_status = %s, index_error = %s, index_attempts = index_attempts + 1,
                indexed_at = CASE WHEN %s THEN NULL ELSE now() END
            WHERE status = 'ready' AND index_status IN ('pending', 'retrying')
              AND document_id = %s AND current_job_id = %s AND updated_at = %s
        """, [
            ("retrying" if failed else "visible", "snapshot_reload_failed" if failed else "",
             failed, *revision)
            for revision in revisions
        ])


def indexed_document_ids(index: Any) -> set[str]:
    if hasattr(index, "lexical"):
        return indexed_document_ids(index.lexical)
    if hasattr(index, "channels"):
        return set().union(*(indexed_document_ids(child) for _, child, _ in index.channels))
    return {chunk.document_id for chunk in index.chunks}


class Publisher:
    """Coalesce pending work. Manual and automatic reloads share one critical section."""

    def __init__(self, dsn: str, load: Callable, swap: Callable) -> None:
        self.dsn = dsn
        self.load = load
        self.swap = swap
        self.lock = threading.Lock()

    def refresh(self, *, force: bool = False):
        with self.lock:
            revisions = pending(self.dsn) if self.dsn else []
            if not revisions and not force:
                return None
            try:
                rebuilt = self.load()
                if revisions:
                    included = indexed_document_ids(rebuilt)
                    if any(doc not in included for doc, _, _ in revisions):
                        raise ValueError("snapshot omitted a pending document")
            except Exception:
                if revisions:
                    record(self.dsn, revisions, failed=True)
                raise
            self.swap(rebuilt)
            if revisions:
                record(self.dsn, revisions, failed=False)
            return rebuilt

    def run(self, stop: threading.Event) -> None:
        delay = 1
        while not stop.wait(delay):
            try:
                self.refresh()
                delay = 1
            except Exception:
                delay = min(60, delay * 2)
                log.exception("Snapshot publication failed. Retrying in %ds", delay)
