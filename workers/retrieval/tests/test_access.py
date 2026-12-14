import hashlib
import json

from fastapi.testclient import TestClient

from core.retrieval.chunking import Page
from core.retrieval.documents import DocumentMeta
from workers.retrieval.app import create_app
from workers.retrieval.index import BM25Index


def test_retrieval_uses_the_token_scope_for_search_read_and_reload(monkeypatch) -> None:
    reader = "a" * 43
    writer = "b" * 43
    monkeypatch.setenv("KB_ACCESS_TOKENS", json.dumps({
        hashlib.sha256(reader.encode()).hexdigest(): {"knowledge_base_id": "finance"},
        hashlib.sha256(writer.encode()).hexdigest(): {"knowledge_base_id": "policy", "write": True},
    }))
    finance = {"Authorization": f"Bearer {reader}"}
    policy = {"Authorization": f"Bearer {writer}"}
    documents = {
        "report": DocumentMeta("report", knowledge_base_id="finance"),
        "rules": DocumentMeta("rules", knowledge_base_id="policy"),
    }
    finance_page = Page("report", 1, "retention 7 years")
    finance_only = BM25Index.from_pages([finance_page], documents={"report": documents["report"]})
    index = BM25Index.from_pages(
        [finance_page, Page("rules", 1, "retention 14 years\npolicy"), Page("legacy", 1, "retention 2 years")],
        documents=documents,
    )
    client = TestClient(create_app(index, loader=lambda: index))
    query = {"query": "retention policy"}
    assert client.post("/search", json=query, headers={"X-Knowledge-Base-ID": "finance"}).status_code == 401

    hits = client.post("/search", json=query, headers={**finance, "X-Knowledge-Base-ID": "policy"}).json()["hits"]
    assert [hit["document_id"] for hit in hits] == ["report"]
    assert hits[0]["score"] == finance_only.search(query["query"])[0].score
    assert client.post("/search", json=query, headers=policy).json()["hits"][0]["document_id"] == "rules"

    denied = client.post("/search", headers=finance, json={**query, "filters": {"knowledge_base_id": "policy"}})
    assert denied.status_code == 403
    hidden = client.post("/search", headers=finance, json={**query, "filters": {"document_id": "rules"}})
    assert hidden.json() == {"hits": []}

    def read(document_id: str, headers: dict[str, str]):
        return client.post("/read", json={"document_id": document_id, "page": 1}, headers=headers)

    assert read("report", finance).json()["text"] == "retention 7 years"
    assert read("rules", finance).status_code == 404
    assert read("legacy", policy).status_code == 404
    assert [d["document_id"] for d in client.post("/documents/list", json={}, headers=finance).json()["documents"]] == ["report"]
    assert [d["document_id"] for d in client.post("/documents/list", json={}, headers=policy).json()["documents"]] == ["rules"]
    assert client.post("/documents/list", json={"filters": {"knowledge_base_id": "policy"}}, headers=finance).status_code == 403
    assert client.post("/documents/list", json={}).status_code == 401
    assert client.post("/reload", headers=finance).status_code == 403
    assert client.post("/reload", headers=policy).json() == {"status": "reloaded"}
    assert "documents" not in client.get("/readyz").json()


def test_anonymous_compatibility_is_limited_to_the_default_knowledge_base(monkeypatch) -> None:
    monkeypatch.delenv("KB_ACCESS_TOKENS", raising=False)
    index = BM25Index.from_pages(
        [Page("legacy", 1, "document retention"), Page("private", 1, "document retention")],
        documents={"private": DocumentMeta("private", knowledge_base_id="finance")},
    )
    client = TestClient(create_app(index))
    response = client.post("/search", json={"query": "retention"})
    assert [hit["document_id"] for hit in response.json()["hits"]] == ["legacy"]
    assert client.post("/read", json={"document_id": "private", "page": 1}).status_code == 404
