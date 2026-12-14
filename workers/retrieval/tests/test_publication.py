from types import SimpleNamespace

import psycopg
import pytest
from fastapi.testclient import TestClient

from core.retrieval.chunking import Page
from workers.retrieval import publication
from workers.retrieval.app import _default_index, create_app
from workers.retrieval.index import BM25Index


def test_auto_refresh_coalesces_retries_and_acknowledges_after_swap(monkeypatch):
    revisions = [("a", "job1", 1), ("b", "job2", 2)]
    active = [None]
    events = []
    snapshots = iter([OSError("temporarily unavailable"), BM25Index.from_pages([
        Page("a", 1, "alpha"), Page("b", 1, "beta"),
    ])])

    def load():
        result = next(snapshots)
        if isinstance(result, Exception):
            raise result
        return result

    monkeypatch.setattr(publication, "pending", lambda _: revisions)
    monkeypatch.setattr(publication, "record", lambda _, batch, failed: events.append((batch, failed, active[-1])))
    publisher = publication.Publisher("db", load, active.append)
    with pytest.raises(OSError):
        publisher.refresh()
    assert events == [(revisions, True, None)]
    rebuilt = publisher.refresh()
    assert events[-1] == (revisions, False, rebuilt)
    assert active[-1] is rebuilt
    monkeypatch.setattr(publication, "pending", lambda _: [])
    assert publisher.refresh() is None


def test_loader_error_never_replaces_snapshot(monkeypatch):
    def unavailable(*args):
        raise psycopg.OperationalError("database unavailable")

    monkeypatch.delenv("KB_ACCESS_TOKENS", raising=False)
    monkeypatch.setenv("RETRIEVAL_CHANNEL", "expanded")
    monkeypatch.setenv("DATABASE_URL", "test")
    monkeypatch.setattr("workers.retrieval.pg_store.load_from_postgres", unavailable)
    previous = BM25Index.from_pages([Page("old", 1, "retention")])
    client = TestClient(create_app(previous, loader=_default_index))
    assert client.post("/reload").status_code == 503
    assert client.post("/search", json={"query": "retention"}).json()["hits"][0]["document_id"] == "old"


def test_refresh_backoff_is_bounded_and_resets(monkeypatch):
    delays = []
    publisher = publication.Publisher("", None, None)

    def refresh():
        if len(delays) < 8:
            raise RuntimeError("mock failure")

    monkeypatch.setattr(publisher, "refresh", refresh)
    publisher.run(SimpleNamespace(wait=lambda n: delays.append(n) or len(delays) == 9))
    assert delays == [1, 2, 4, 8, 16, 32, 60, 60, 1]


def test_do_not_acknowledge_an_empty_rebuild(monkeypatch):
    monkeypatch.setattr(publication, "pending", lambda _: [("doc", "upload", 1)])
    outcomes = []
    monkeypatch.setattr(publication, "record", lambda _, batch, failed: outcomes.append(failed))
    publisher = publication.Publisher("db", lambda: BM25Index.from_pages([]), outcomes.append)
    with pytest.raises(ValueError, match="omitted"):
        publisher.refresh()
    assert outcomes == [True]
