from fastapi.testclient import TestClient

from workers.retrieval.app import app, create_app
from core.retrieval.chunking import Page
from core.retrieval.documents import DocumentMeta
from workers.retrieval.index import BM25Index

client = TestClient(app)


def test_healthz() -> None:
    response = client.get("/healthz")

    assert response.status_code == 200
    assert response.json() == {"status": "ok", "service": "retrieval"}


def test_search_without_corpus_returns_empty() -> None:
    response = client.post("/search", json={"query": "2023年营业成本为什么重述？"})

    assert response.status_code == 200
    assert response.json() == {"hits": []}


def test_search_returns_hits_with_locator() -> None:
    index = BM25Index.from_pages(
        [
            Page(
                "midea-2024",
                159,
                "合并及公司利润表\n营业收入 407,149,600\n营业成本 2,928,031",
            )
        ]
    )
    local = TestClient(create_app(index))

    response = local.post("/search", json={"query": "营业收入", "top_k": 3})

    assert response.status_code == 200
    assert response.headers["X-Request-ID"].startswith("req_")
    hits = response.json()["hits"]
    assert hits
    assert hits[0]["document_id"] == "midea-2024"
    assert hits[0]["chunk_id"].startswith("midea-2024:p159:c")
    assert hits[0]["locator"]["page"] == 159
    assert hits[0]["locator"]["line_start"] >= 1
    assert "section" not in hits[0]["locator"]
    assert "营业收入" in hits[0]["text"]


def test_search_filters_by_document_metadata() -> None:
    index = BM25Index.from_pages(
        [
            Page("doc-a", 1, "营业收入 1"),
            Page("doc-b", 1, "营业收入 2"),
        ],
        documents={
            "doc-a": DocumentMeta("doc-a", "AAA.HK", 2024, "annual_report"),
            "doc-b": DocumentMeta("doc-b", "BBB.HK", 2025, "interim_report"),
        },
    )
    local = TestClient(create_app(index))

    response = local.post(
        "/search",
        json={"query": "营业收入", "filters": {"company": "BBB.HK"}},
    )

    assert response.status_code == 200
    hits = response.json()["hits"]
    assert [hit["document_id"] for hit in hits] == ["doc-b"]


def test_search_rejects_unknown_filter() -> None:
    response = client.post(
        "/search",
        json={"query": "营业收入", "filters": {"unknown": "x"}},
    )

    assert response.status_code == 400
    body = response.json()
    assert body["error"]["code"] == "invalid_request"
    assert "unknown filter" in body["error"]["message"]


def test_search_rejects_empty_query() -> None:
    response = client.post("/search", json={"query": ""})

    assert response.status_code == 400
    assert response.json()["error"]["code"] == "invalid_request"


def test_search_rejects_top_k_out_of_range() -> None:
    response = client.post("/search", json={"query": "x", "top_k": 0})

    assert response.status_code == 400
    assert response.json()["error"]["code"] == "invalid_request"


def test_search_rejects_unknown_body_field() -> None:
    response = client.post("/search", json={"query": "x", "extra": "not-allowed"})

    assert response.status_code == 400
    assert response.json()["error"]["code"] == "invalid_request"


def test_search_filters_by_enterprise_kb_metadata() -> None:
    index = BM25Index.from_pages(
        [
            Page("policy-new", 1, "差旅报销审批规定\n出差住宿上限 500 元"),
            Page("policy-old", 1, "差旅报销审批规定\n出差住宿上限 400 元"),
            Page("disclosure-1", 1, "差旅费及披露说明\n年度费用 500 元"),
        ],
        documents={
            "policy-new": DocumentMeta(
                "policy-new",
                doc_type="policy",
                title="差旅制度 2026 版",
                category="policy",
                visibility="internal",
                lifecycle_status="active",
            ),
            "policy-old": DocumentMeta(
                "policy-old",
                doc_type="policy",
                title="差旅制度 2023 版",
                category="policy",
                visibility="internal",
                lifecycle_status="superseded",
            ),
            "disclosure-1": DocumentMeta(
                "disclosure-1",
                doc_type="annual_report",
                title="2025 年报",
                category="financial_disclosure",
                visibility="public_shareholder",
                lifecycle_status="active",
            ),
        },
    )
    local = TestClient(create_app(index))

    response = local.post(
        "/search",
        json={
            "query": "差旅住宿上限",
            "filters": {
                "category": "policy",
                "visibility": "internal",
                "lifecycle_status": "active",
            },
        },
    )
    assert response.status_code == 200
    assert [hit["document_id"] for hit in response.json()["hits"]] == ["policy-new"]


def test_read_page_returns_full_and_sliced_lines() -> None:
    index = BM25Index.from_pages(
        [Page("policy-1", 2, "第三章 报销规定\n第十二条 住宿标准 500 元。\n第十三条 例外需总监审批。")],
        documents={
            "policy-1": DocumentMeta(
                "policy-1",
                title="内部费用制度",
                category="policy",
                visibility="internal",
                lifecycle_status="active",
            )
        },
    )
    local = TestClient(create_app(index))

    full = local.post("/read", json={"document_id": "policy-1", "page": 2})
    assert full.status_code == 200
    body = full.json()
    assert body["total_lines"] == 3
    assert body["line_start"] == 1
    assert body["line_end"] == 3
    assert "第十三条 例外需总监审批。" in body["text"]
    assert body["numbered_text"].startswith("1: 第三章 报销规定")
    assert body["title"] == "内部费用制度"
    assert body["visibility"] == "internal"

    sliced = local.post(
        "/read",
        json={"document_id": "policy-1", "page": 2, "line_start": 2, "line_end": 3},
    )
    assert sliced.status_code == 200
    assert sliced.json()["text"] == "第十二条 住宿标准 500 元。\n第十三条 例外需总监审批。"
    assert sliced.json()["numbered_text"].startswith("2: 第十二条")


def test_read_page_rejects_bad_range_and_missing_page() -> None:
    index = BM25Index.from_pages([Page("doc-a", 1, "第一行\n第二行")])
    local = TestClient(create_app(index))

    bad_range = local.post(
        "/read",
        json={"document_id": "doc-a", "page": 1, "line_start": 3, "line_end": 1},
    )
    assert bad_range.status_code == 400
    assert bad_range.json()["error"]["code"] == "invalid_request"

    missing = local.post("/read", json={"document_id": "doc-a", "page": 99})
    assert missing.status_code == 404
    assert missing.json()["error"]["code"] == "not_found"


def test_readyz_and_reload_swap_active_index() -> None:
    initial = BM25Index.from_pages([Page("doc-1", 1, "旧内容")])
    updated = BM25Index.from_pages(
        [Page("doc-2", 1, "新制度出差标准")],
        documents={"doc-2": DocumentMeta("doc-2", category="policy")},
    )
    local = TestClient(create_app(initial, loader=lambda: updated))

    ready = local.get("/readyz")
    assert ready.status_code == 200
    assert ready.json()["pages"] == 1
    assert local.post("/search", json={"query": "新制度"}).json()["hits"] == []

    reloaded = local.post("/reload")
    assert reloaded.status_code == 200
    assert reloaded.json()["status"] == "reloaded"
    assert reloaded.json()["documents"] == 1
    hits = local.post("/search", json={"query": "新制度"}).json()["hits"]
    assert hits and hits[0]["document_id"] == "doc-2"


def test_list_documents_filters_metadata_and_counts_pages() -> None:
    index = BM25Index.from_pages(
        [
            Page("pol-2026", 1, "第一章 总则"),
            Page("pol-2026", 2, "第二章 住宿标准"),
            Page("pol-2024", 1, "旧版制度"),
            Page("fin-2025", 1, "2025 年报"),
        ],
        documents={
            "pol-2026": DocumentMeta(
                "pol-2026",
                title="差旅制度 2026 版",
                company="ENT.SZ",
                year=2026,
                doc_type="policy",
                category="policy",
                visibility="internal",
                lifecycle_status="active",
            ),
            "pol-2024": DocumentMeta(
                "pol-2024",
                title="差旅制度 2024 版",
                company="ENT.SZ",
                year=2024,
                doc_type="policy",
                category="policy",
                visibility="internal",
                lifecycle_status="superseded",
            ),
            "fin-2025": DocumentMeta(
                "fin-2025",
                title="2025 年度报告",
                company="ENT.SZ",
                year=2025,
                doc_type="annual_report",
                category="financial_disclosure",
                visibility="public_shareholder",
                lifecycle_status="active",
            ),
        },
    )
    local = TestClient(create_app(index))

    all_docs = local.post("/documents/list", json={})
    assert all_docs.status_code == 200
    assert all_docs.headers["Cache-Control"] == "private, no-store"
    by_id = {doc["document_id"]: doc for doc in all_docs.json()["documents"]}
    assert list(by_id) == ["fin-2025", "pol-2024", "pol-2026"]
    assert by_id["pol-2026"]["page_count"] == 2
    assert by_id["pol-2026"]["lifecycle_status"] == "active"

    filtered = local.post(
        "/documents/list",
        json={"filters": {"category": "policy", "lifecycle_status": "active"}},
    )
    assert filtered.status_code == 200
    assert [doc["document_id"] for doc in filtered.json()["documents"]] == ["pol-2026"]

    bad = local.post("/documents/list", json={"filters": {"unknown": "x"}})
    assert bad.status_code == 400
    assert bad.json()["error"]["code"] == "invalid_request"
