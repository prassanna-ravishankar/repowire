# /// script
# requires-python = ">=3.11"
# dependencies = ["websockets==17.4", "PyYAML==6.0.5"]
# ///
"""Private scout@managed pilot. Never proxies requests to a local daemon."""

import argparse
import base64
import json
import logging
import secrets
import socket
import sys
import time
from pathlib import Path

import yaml
from websockets.sync.client import connect

HOST = "relay.repowire.io"
URL = f"wss://{HOST}"
SMOKE = "What is 17 plus 25? Reply with the number only."


class Failure(Exception):
    """Only locally defined, safe diagnostics."""


def relay_key():
    config = yaml.safe_load((Path.home() / ".repowire/config.yaml").read_text())
    relay = config["relay"]
    if relay.get("url", URL) not in (URL, f"https://{HOST}"):
        raise Failure("Expected the production relay origin.")
    if relay.get("enabled") is False:
        raise Failure("Relay disabled in config.")
    key = relay["api_key"]
    if (
        not isinstance(key, str)
        or not key
        or not key.isascii()
        or not key.isprintable()
        or " " in key
    ):
        raise Failure("Invalid relay key in config.")
    return key


def encode(body):
    return base64.b64encode(json.dumps(body).encode()).decode()


def decode(frame):
    return json.loads(base64.b64decode(frame["body"], validate=True))


class Pilot:
    def __init__(self, ws, machine):
        self.ws = ws
        self.machine = machine
        self.peer = {"peer_id": machine, "display_name": "pilot", "circle": "managed"}
        self.ask_id = self.epoch = self.push = None
        self.deadline = time.monotonic() + 120

    def send(self, **frame):
        self.ws.send(json.dumps(frame))

    def receive(self, until):
        remaining = min(until, self.deadline) - time.monotonic()
        if remaining <= 0:
            raise TimeoutError
        frame = json.loads(self.ws.recv(timeout=remaining))
        if frame["type"] == "machine_hello_ack":
            if (
                frame["id"] != self.machine
                or frame.get("home") is not False
                or frame.get("error")
            ):
                raise Failure("Unsafe or invalid machine hello.")
        elif frame["type"] in ("remote_request", "http_request"):
            # Never serve other traffic or acknowledge another ask's settlement.
            status = 404
            if (
                self.ask_id
                and frame["type"] == "remote_request"
                and frame.get("from_machine") == "managed"
                and frame.get("method") == "POST"
                and frame.get("path") == "/remote/settled"
            ):
                body = decode(frame)
                if (
                    body.get("id") == self.ask_id
                    and body.get("store_epoch") == self.epoch
                ):
                    if self.push is not None and self.push != body:
                        raise Failure("Settlement changed.")
                    self.push = body
                    status = 200
            self.send(
                type="http_response",
                request_id=frame["request_id"],
                status=status,
                body=encode({}),
            )
        return frame

    def request(self, path=None, **data):
        rid = "r-" + secrets.token_hex(16)
        if path is None:
            self.send(type="machine_list", id=rid)
        else:
            self.send(
                type="machine_request",
                id=rid,
                machine="managed",
                method="POST",
                path=path,
                body=encode({"from": self.peer, **data}),
            )
        until = time.monotonic() + 35
        while True:
            frame = self.receive(until)
            if frame["type"] == "machine_response" and frame["id"] == rid:
                if frame["status"] != 200:
                    raise Failure(
                        f"Relay request failed (HTTP {int(frame['status'])})."
                    )
                return decode(frame)

    def discover(self):
        self.send(
            type="machine_hello",
            id=self.machine,
            kind="daemon",
            backends=[],
            capabilities={"inbox": False},
        )
        until = time.monotonic() + 10
        while self.receive(until)["type"] != "machine_hello_ack":
            pass
        machines = self.request()
        if not any(
            d["id"] == "managed" and d["kind"] == "managed"
            for d in machines["descriptors"]
        ):
            raise Failure("Managed machine unavailable.")
        listing = self.request("/remote/peers", name="scout")
        self.epoch = listing["store_epoch"]
        for p in listing["peers"]:
            if (
                self.epoch
                and p["peer_id"] == "scout"
                and p["circle"] == "managed"
                and p["backend"] == "managed"
                and p["status"] in ("online", "busy")
            ):
                self.responder = p["display_name"]
                return "scout@managed " + p["status"]
        raise Failure("Scout unavailable in the managed circle.")

    def check(self, receipt):
        if (
            receipt["id"] != self.ask_id
            or receipt["store_epoch"] != self.epoch
            or receipt["responder"] != self.responder
            or receipt["state"] not in ("open", "settled")
        ):
            raise Failure("Mismatched receipt.")

    def ask(self, text, smoke):
        self.ask_id = f"ask-{int(time.time())}-{secrets.token_hex(16)}"
        create = {
            "id": self.ask_id,
            "to_peer": "scout",
            "text": text,
            "expected_epoch": self.epoch,
        }
        self.check(self.request("/remote/ask", **create))
        while True:
            receipt = self.request("/remote/asks/" + self.ask_id, wait=15)
            self.check(receipt)
            if receipt["state"] == "settled":
                break
        if receipt.get("close_reason") != "ack_with_msg" or not receipt.get("reply"):
            raise Failure("Scout settled without an answer. Check provider and budget.")
        if smoke:
            if self.request("/remote/ask", **create) != receipt:
                raise Failure("Same-ID replay returned a different receipt.")
            until = time.monotonic() + 10
            while self.push is None:
                self.receive(until)
            if any(
                self.push.get(k) != receipt[k]
                for k in ("id", "store_epoch", "close_reason", "reply")
            ):
                raise Failure("Settlement and readback disagree.")
            return (
                "Smoke passed: settlement acknowledged, readback and replay match. "
                + self.ask_id
            )
        return receipt["reply"]


def run(command):
    text = SMOKE
    if command == "ask":
        data = sys.stdin.buffer.read(64001)
        if len(data) > 64000 or not data.strip():
            raise Failure("Expected 1–64000 bytes of nonblank UTF-8 on stdin.")
        text = data.decode()
    key = relay_key()
    machine = "pilot-" + secrets.token_hex(12)
    uri = f"{URL}/ws/relay?daemon_id={machine}&install={secrets.token_hex(16)}"
    # A preconnected socket prevents websockets from following redirects.
    # No proxy, reconnect loop, debug headers, or listener for inbound traffic.
    logger = logging.getLogger("pilot")
    logger.disabled = True
    with (
        socket.create_connection((HOST, 443), timeout=10) as sock,
        connect(
            uri,
            sock=sock,
            proxy=None,
            logger=logger,
            close_timeout=3,
            additional_headers={"Authorization": "Bearer " + key},
        ) as ws,
    ):
        pilot = Pilot(ws, machine)
        result = pilot.discover()
        if command != "list":
            result = pilot.ask(text, command == "smoke")
    # Render model output as untrusted text, never terminal control sequences.
    return "".join(
        c for c in result.replace(key, "[redacted]") if c.isprintable() or c in "\n\t"
    )


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("command", choices=["list", "ask", "smoke"])
    args = parser.parse_args()
    try:
        print(run(args.command))
        return 0
    except Failure as exc:
        print(exc, file=sys.stderr)
    except Exception:  # noqa: BLE001 - prevent config or network exceptions leaking credentials
        # Config, handshake and model data may all contain secrets.
        print(
            "Pilot failed. Check config, connectivity and relay state.", file=sys.stderr
        )
    if args.command != "list":
        print(
            "Delivery may be uncertain. A new run creates a new ask.", file=sys.stderr
        )
    return 1


if __name__ == "__main__":
    sys.exit(main())
