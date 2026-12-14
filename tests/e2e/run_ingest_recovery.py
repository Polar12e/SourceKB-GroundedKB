"""Real upload, crash recovery and publication against a disposable PostgreSQL."""

from contextlib import contextmanager, ExitStack
import hashlib
import json
import os
from pathlib import Path
import secrets
import socket
import subprocess
import sys
import tempfile
import time
from unittest.mock import patch

from fastapi.testclient import TestClient
import httpx
import psycopg


def wait(probe, timeout=15):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        try:
            result = probe()
            if result:
                return result
        except (httpx.ConnectError, psycopg.OperationalError):
            pass
        time.sleep(0.1)
    raise TimeoutError(f"timeout waiting for {probe}")


def free_port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


@contextmanager
def database():
    password = secrets.token_urlsafe(24)
    cid = subprocess.check_output([
        "docker", "run", "--rm", "--detach", "--publish", "127.0.0.1::5432",
        "--env", "POSTGRES_PASSWORD", "pgvector/pgvector:pg16",
    ], env={**os.environ, "POSTGRES_PASSWORD": password}, text=True).strip()
    try:
        addr = subprocess.check_output(["docker", "port", cid, "5432/tcp"], text=True).strip()
        dsn = f"postgresql://postgres:{password}@{addr}/postgres?sslmode=disable"
        with wait(lambda: psycopg.connect(dsn, autocommit=True, connect_timeout=2)) as conn:
            conn.execute(Path("internal/store/schema.sql").read_text())
            yield dsn, conn
    finally:
        subprocess.run(["docker", "stop", "--time", "3", cid], check=True, stdout=subprocess.DEVNULL)


@contextmanager
def service(command, url):
    with subprocess.Popen(command) as process:
        try:
            wait(lambda: httpx.get(url + "/healthz", trust_env=False).is_success)
            yield process
        finally:
            process.terminate()
            process.wait(timeout=12)


def exercise(root, conn):
    # Import only after selecting the disposable DB, never the developer's DB.
    from workers.retrieval.publication import pending, record

    parser = ingest = free_port()
    while ingest == parser:
        ingest = free_port()
    parser_url = f"http://127.0.0.1:{parser}"
    ingest_url = f"http://127.0.0.1:{ingest}"
    binary = str(root / "ingest")
    subprocess.run(["go", "build", "-o", binary, "./services/ingest/cmd/ingest"], check=True)
    os.environ.update(INGEST_PORT=str(ingest), PARSER_URL=parser_url, INGEST_UPLOAD_DIR=str(root))
    token = secrets.token_urlsafe(32)
    grant = {"knowledge_base_id": "tenant", "write": True}
    os.environ["KB_ACCESS_TOKENS"] = json.dumps({hashlib.sha256(token.encode()).hexdigest(): grant})
    from workers.retrieval.app import create_app
    with ExitStack() as stack:
        client = stack.enter_context(httpx.Client(
            base_url=ingest_url, headers={"Authorization": "Bearer " + token}, trust_env=False,
        ))
        stack.enter_context(service([sys.executable, "-m", "uvicorn", "workers.parser.app:app",
                                     "--host", "127.0.0.1", "--port", str(parser)], parser_url))
        # Model the state left behind by older workers and by a live lease.
        for stage in ("queued", "parsing", "indexing", "leased", "missing"):
            path = root / f"{stage}.txt"
            text = "recovery " + stage
            digest = hashlib.sha256(text.encode()).hexdigest()
            if stage != "missing":
                path.write_text(text)
            status = "parsing" if stage == "leased" else "queued" if stage == "missing" else stage
            conn.execute("""
                INSERT INTO documents (document_id,knowledge_base_id,source,title,source_file,sha256,status)
                VALUES (%s,'tenant','upload','Test',%s,%s,%s)
            """, (stage, str(path), digest, status))
            conn.execute("""
                INSERT INTO ingest_jobs (job_id,document_id,sha256,status,lease_until)
                VALUES (%s,%s,%s,%s,CASE WHEN %s THEN now()+interval '1 hour' END)
            """, (stage, stage, digest, status, stage == "leased"))

        worker = stack.enter_context(service([binary], ingest_url))

        def doc(name):
            return client.get("/documents/" + name).raise_for_status().json()

        for name in ("queued", "parsing", "indexing"):
            wait(lambda: doc(name)["status"] == "ready")
            assert doc(name)["index_status"] == "pending"
        wait(lambda: doc("missing")["status"] == "failed")
        assert doc("leased")["status"] == "parsing"
        conn.execute("UPDATE ingest_jobs SET lease_until=now() WHERE job_id='leased'")
        wait(lambda: doc("leased")["status"] == "ready")
        print("PASS recovery, legacy migration, lease exclusion, missing file and pending visibility")

        # Stop the process after parsing but before the transaction can install chunks.
        with conn.transaction():
            conn.execute("LOCK TABLE document_chunks IN ACCESS EXCLUSIVE MODE")
            response = client.post("/documents", data={"title": "crash", "document_id": "crash"},
                                   files={"file": ("crash.txt", b"interrupted")})
            assert response.status_code == 202
            wait(lambda: doc("crash")["status"] == "indexing")
            worker.kill()
            worker.wait(timeout=5)
        conn.execute("UPDATE ingest_jobs SET lease_until=now() WHERE document_id='crash'")
        stack.enter_context(service([binary], ingest_url))
        wait(lambda: doc("crash")["status"] == "ready")
        assert conn.execute("SELECT attempt FROM ingest_jobs WHERE document_id='crash'").fetchone() == (2,)
        assert conn.execute("SELECT count(*) FROM document_chunks WHERE document_id='crash'").fetchone() == (1,)
        print("PASS process killed during indexing, reclaimed on restart, no duplicate chunks")

        retrieval = stack.enter_context(TestClient(create_app(), headers=client.headers))
        wait(lambda: doc("queued")["index_status"] == "visible")

        def search(term):
            return retrieval.post("/search", json={"query": term}).raise_for_status().json()["hits"]

        def upload(text):
            response = client.post("/documents", data={"title": "test", "document_id": "new"},
                                   files={"file": ("new.txt", text.encode())})
            assert response.status_code == 202, response.text
            wait(lambda: doc("new")["status"] == "ready")

        with patch("workers.retrieval.pg_store.load_from_postgres", side_effect=psycopg.OperationalError("test outage")):
            upload("alphabetical")
            wait(lambda: doc("new")["index_status"] == "retrying")
            assert doc("new")["index_error"] == "snapshot_reload_failed"
            assert doc("new")["index_attempts"] > 0
            assert search("recovery") and not search("alphabetical")
            stale = pending(os.environ["DATABASE_URL"])
            upload("replacement")
            record(os.environ["DATABASE_URL"], stale, failed=False)
            assert doc("new")["index_status"] != "visible"
        wait(lambda: doc("new")["index_status"] == "visible")
        assert doc("new")["indexed_at"] and not doc("new").get("index_error")
        assert search("replacement")[0]["document_id"] == "new"
        assert not search("alphabetical")
        assert conn.execute("SELECT max(attempt) FROM ingest_jobs WHERE document_id='new'").fetchone()[0] == 1
        print("PASS scoped upload, old snapshot retention, stale acknowledgement, automatic retry and search")


if __name__ == "__main__":
    with database() as (dsn, conn), tempfile.TemporaryDirectory() as tmp:
        os.environ.update(DATABASE_URL=dsn, RETRIEVAL_CHANNEL="expanded", KB_ACCESS_TOKENS="")
        exercise(Path(tmp), conn)
