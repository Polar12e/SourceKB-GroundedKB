"""Start and supervise the local retrieval, model gateway, agent and gateway."""

from __future__ import annotations

import argparse
import json
import os
import signal
import socket
import subprocess
import sys
import time
import urllib.request
from collections.abc import Iterator, Mapping
from contextlib import ExitStack, contextmanager
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
SERVICE_PORTS = {"retrieval": 8081, "model-gateway": 8084, "agent": 8083, "gateway": 8080}
SYSTEM_PORT_OFFSET = 10000
EVAL_PORT_OFFSET = 11000


def port_variable(service: str) -> str:
    return f"{service.upper().replace('-', '_')}_PORT"


def local_ports(offset: int = 0, *, prefix: str | None = None) -> dict[str, int]:
    ports = {service: port + offset for service, port in SERVICE_PORTS.items()}
    if prefix is not None:
        for service, port in ports.items():
            ports[service] = int(os.getenv(prefix + port_variable(service)) or port)
    return ports


def local_url(port: int) -> str:
    return f"http://127.0.0.1:{port}"


def _check_ports(ports: Mapping[str, int]) -> None:
    if len(set(ports.values())) != len(ports):
        raise ValueError("local services need distinct ports")
    for service, port in ports.items():
        if not 1 <= port <= 65535:
            raise ValueError(f"{service} port must be between 1 and 65535")
        try:
            with socket.socket() as listener:
                listener.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
                listener.bind(("127.0.0.1", port))
        except OSError as exc:
            raise RuntimeError(f"{service} cannot use {local_url(port)}: {exc}") from exc


def _wait_ready(service: str, process: subprocess.Popen, port: int, log: Path, timeout: int) -> dict:
    path = "/readyz" if service == "retrieval" else "/healthz"
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if process.poll() is not None:
            raise RuntimeError(f"{service} exited during startup ({process.returncode}); see {log}")
        try:
            with urllib.request.urlopen(local_url(port) + path, timeout=1) as response:
                return json.load(response)
        except (OSError, json.JSONDecodeError):
            time.sleep(0.1)
    raise RuntimeError(f"{service} did not become ready at {local_url(port)}; see {log}")


def _stop(process: subprocess.Popen) -> None:
    if process.poll() is None:
        process.terminate()
        try:
            process.wait(timeout=5)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait()


@contextmanager
def running_stack(
    ports: Mapping[str, int],
    env: Mapping[str, str],
    *,
    log_prefix: str = "",
    use_upstream_overrides: bool = False,
) -> Iterator[dict]:
    """Yield retrieval readiness once all processes have started."""
    _check_ports(ports)
    subprocess.run(["make", "-s", "build"], cwd=ROOT, check=True)
    service_env = {**env, **{port_variable(service): str(port) for service, port in ports.items()}}
    for service in ("retrieval", "agent", "model-gateway"):
        key = service.upper().replace("-", "_") + "_URL"
        if not use_upstream_overrides or not service_env.get(key):
            service_env[key] = local_url(ports[service])

    logs = ROOT / ".tools"
    logs.mkdir(exist_ok=True)
    semantic = service_env.get("RETRIEVAL_CHANNEL", "").startswith("pgvector")
    retrieval_timeout = 300 if semantic else 60
    with ExitStack() as cleanup:
        readiness = {}
        for service in SERVICE_PORTS:
            port = ports[service]
            command = [str(ROOT / "bin" / service)]
            if service == "retrieval":
                command = [
                    sys.executable, "-m", "uvicorn", "workers.retrieval.app:app",
                    "--host", "127.0.0.1", "--port", str(port),
                ]
            log = logs / f"{log_prefix}{service}.log"
            with log.open("wb") as handle:
                process = subprocess.Popen(command, cwd=ROOT, env=service_env, stdout=handle, stderr=subprocess.STDOUT)
            cleanup.callback(_stop, process)
            timeout = retrieval_timeout if service == "retrieval" else 15
            readiness[service] = _wait_ready(service, process, port, log, timeout)
        yield readiness["retrieval"]


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("mode", choices=("dev", "system"))
    options, passthrough = parser.parse_known_args(argv)
    env = dict(os.environ)
    if options.mode == "system":
        ports = local_ports(SYSTEM_PORT_OFFSET, prefix="E2E_")
        fixtures = ROOT / "tests" / "e2e" / "fixtures"
        env.update({f"E2E_{port_variable(service)}": str(port) for service, port in ports.items()})
        env.update(
            RETRIEVAL_CORPUS=str(fixtures / "pages.jsonl"),
            RETRIEVAL_MANIFEST=str(fixtures / "documents.json"),
            RETRIEVAL_CHANNEL="expanded",
            LLM_ENABLED="false",
        )
        env.pop("DATABASE_URL", None)
        env.pop("KB_ACCESS_TOKENS", None)
        with running_stack(ports, env, log_prefix="system-"):
            return subprocess.run(
                [sys.executable, str(ROOT / "tests" / "e2e" / "run_system.py"), *passthrough],
                cwd=ROOT, env=env,
            ).returncode

    if passthrough:
        parser.error(f"unexpected arguments: {' '.join(passthrough)}")
    ports = local_ports(prefix="")
    corpus = Path(env.get("RETRIEVAL_CORPUS") or ROOT / "data" / "private" / "corpus" / "pages.jsonl")
    if corpus.is_file():
        env["RETRIEVAL_CORPUS"] = str(corpus)
    elif not env.get("DATABASE_URL"):
        print("warning: corpus not found; /search returns no hits", file=sys.stderr)
        env.pop("RETRIEVAL_CORPUS", None)
    env["RETRIEVAL_MANIFEST"] = env.get("RETRIEVAL_MANIFEST") or str(ROOT / "data" / "manifests" / "documents.json")
    with running_stack(ports, env, use_upstream_overrides=True):
        for service, port in ports.items():
            print(f"{service:<13} {local_url(port)}", flush=True)
        print("Ctrl-C to stop", flush=True)
        while True:
            signal.pause()


def _handle_term(_signal: int, _frame: object) -> None:
    raise KeyboardInterrupt


if __name__ == "__main__":
    signal.signal(signal.SIGTERM, _handle_term)
    try:
        sys.exit(main())
    except KeyboardInterrupt:
        sys.exit(130)
    except (RuntimeError, ValueError, subprocess.CalledProcessError) as exc:
        sys.exit(str(exc))
