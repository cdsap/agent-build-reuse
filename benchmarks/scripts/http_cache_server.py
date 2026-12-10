#!/usr/bin/env python3
"""Lightweight native Gradle HTTP Build Cache server for ABR-02 benchmarks."""
import argparse
import json
import os
import tempfile
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path


class CacheState:
    def __init__(self, storage_dir: Path):
        self.storage_dir = storage_dir
        self.storage_dir.mkdir(parents=True, exist_ok=True)
        self.lock = threading.Lock()
        self.reset_stats()

    def reset_stats(self):
        with self.lock:
            self.stats = {
                "get_hits": 0,
                "get_misses": 0,
                "get_bytes": 0,
                "put_count": 0,
                "put_bytes": 0,
                "head_hits": 0,
                "head_misses": 0,
            }

    def snapshot_stats(self):
        with self.lock:
            return dict(self.stats)

    def key_path(self, key: str) -> Path:
        safe = key.strip("/")
        if not safe or "/" in safe or "\\" in safe or ".." in safe:
            raise ValueError(f"Invalid cache key: {key}")
        return self.storage_dir / safe


def make_handler(state: CacheState):
    class GradleHttpCacheHandler(BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"

        def log_message(self, fmt, *args):
            return

        def do_GET(self):
            if self.path == "/_stats":
                body = json.dumps(state.snapshot_stats()).encode("utf-8")
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)
                return

            if not self.path.startswith("/cache/"):
                self.send_error(404)
                return

            key = self.path[len("/cache/"):]
            try:
                path = state.key_path(key)
            except ValueError:
                self.send_error(400)
                return

            if not path.is_file():
                with state.lock:
                    state.stats["get_misses"] += 1
                self.send_response(404)
                self.send_header("Content-Length", "0")
                self.end_headers()
                return

            data = path.read_bytes()
            with state.lock:
                state.stats["get_hits"] += 1
                state.stats["get_bytes"] += len(data)
            self.send_response(200)
            self.send_header("Content-Type", "application/vnd.gradle.build-cache-artifact.v2")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)

        def do_HEAD(self):
            if not self.path.startswith("/cache/"):
                self.send_error(404)
                return
            key = self.path[len("/cache/"):]
            try:
                path = state.key_path(key)
            except ValueError:
                self.send_error(400)
                return
            if path.is_file():
                size = path.stat().st_size
                with state.lock:
                    state.stats["head_hits"] += 1
                self.send_response(200)
                self.send_header("Content-Length", str(size))
                self.end_headers()
            else:
                with state.lock:
                    state.stats["head_misses"] += 1
                self.send_response(404)
                self.send_header("Content-Length", "0")
                self.end_headers()

        def do_PUT(self):
            if not self.path.startswith("/cache/"):
                self.send_error(404)
                return
            key = self.path[len("/cache/"):]
            try:
                target = state.key_path(key)
            except ValueError:
                self.send_error(400)
                return

            length = int(self.headers.get("Content-Length", "0"))
            body = self.rfile.read(length) if length > 0 else b""
            fd, tmp_name = tempfile.mkstemp(prefix=".cache-", suffix=".tmp", dir=str(state.storage_dir))
            try:
                with os.fdopen(fd, "wb") as f:
                    f.write(body)
                os.replace(tmp_name, target)
            except Exception:
                if os.path.exists(tmp_name):
                    os.unlink(tmp_name)
                raise

            with state.lock:
                state.stats["put_count"] += 1
                state.stats["put_bytes"] += len(body)
            self.send_response(201)
            self.send_header("Content-Length", "0")
            self.end_headers()

        def do_POST(self):
            if self.path == "/_reset_stats":
                state.reset_stats()
                self.send_response(204)
                self.send_header("Content-Length", "0")
                self.end_headers()
                return
            self.send_error(404)

    return GradleHttpCacheHandler


def start_server(storage_dir: Path, host: str = "127.0.0.1", port: int = 0):
    state = CacheState(storage_dir)
    server = ThreadingHTTPServer((host, port), make_handler(state))
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    return server, state


def main():
    parser = argparse.ArgumentParser(description="Native Gradle HTTP Build Cache fixture server")
    parser.add_argument("--storage-dir", required=True, type=Path)
    parser.add_argument("--host", default="127.0.0.1")
    parser.add_argument("--port", default=5071, type=int)
    args = parser.parse_args()
    server, _ = start_server(args.storage_dir, args.host, args.port)
    actual_port = server.server_address[1]
    print(f"HTTP Build Cache listening on http://{args.host}:{actual_port}/cache/", flush=True)
    try:
        threading.Event().wait()
    except KeyboardInterrupt:
        server.shutdown()


if __name__ == "__main__":
    main()
