#!/usr/bin/env python3
"""Integration test for the mock weewassupd protocol."""

import json
import os
import socket
import sys
import tempfile
import time


class Client:
    def __init__(self, path):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(5)
        self.sock.connect(path)
        self.file = self.sock.makefile("rb")
        self.events = []
        self.next_id = 0

    def send(self, cmd, **fields):
        self.next_id += 1
        request = {"id": self.next_id, "cmd": cmd}
        request.update(fields)
        self.sock.sendall((json.dumps(request) + "\n").encode())
        return self.next_id

    def wait(self, request_id):
        deadline = time.time() + 5
        while time.time() < deadline:
            line = self.file.readline()
            if not line:
                raise AssertionError("daemon closed the socket")
            obj = json.loads(line)
            if obj.get("id") == request_id:
                return obj
            self.events.append(obj)
        raise AssertionError(f"timeout waiting for response {request_id}")

    def close(self):
        self.file.close()
        self.sock.close()


def fail(message):
    print(f"FAIL: {message}")
    sys.exit(1)


def main():
    path = sys.argv[1]
    c = Client(path)

    rid = c.send("login")
    resp = c.wait(rid)
    assert resp["ok"], resp
    assert resp["state"] == "connected", resp
    if not any(e.get("event") == "status" and e.get("state") == "connected"
               for e in c.events):
        fail("no connected status event")
    if sum(1 for e in c.events if e.get("event") == "chat") < 2:
        fail("mock chats were not announced")

    rid = c.send("chats")
    resp = c.wait(rid)
    assert resp["ok"] and len(resp["chats"]) >= 2, resp
    dm = next(ch for ch in resp["chats"] if ch["kind"] == "dm")

    rid = c.send("history", chat=dm["jid"], limit=10)
    resp = c.wait(rid)
    assert resp["ok"] and len(resp["messages"]) >= 3, resp
    timestamps = [m["ts"] for m in resp["messages"]]
    if timestamps != sorted(timestamps):
        fail("history is not chronological")

    rid = c.send("send", chat=dm["jid"], text="integration test")
    resp = c.wait(rid)
    assert resp["ok"], resp
    if not any(e.get("event") == "message" and
               e.get("text") == "integration test"
               for e in c.events):
        fail("sent message was not echoed as an event")

    rid = c.send("send", chat=dm["jid"], text="   ")
    resp = c.wait(rid)
    if resp["ok"]:
        fail("empty message was accepted")

    rid = c.send("read", chat=dm["jid"], message_id="mock-a3",
                 sender=dm["jid"], ts=1700000000)
    resp = c.wait(rid)
    assert resp["ok"], resp

    with tempfile.NamedTemporaryFile(suffix=".png", delete=False) as f:
        f.write(b"\x89PNG\r\n\x1a\n")
        media_path = f.name
    try:
        rid = c.send("upload", chat=dm["jid"], path=media_path,
                     caption="attachment")
        resp = c.wait(rid)
        assert resp["ok"], resp
        if not any(e.get("event") == "message" and
                   e.get("media_path") == media_path for e in c.events):
            fail("upload did not emit a media message event")
    finally:
        os.unlink(media_path)

    # Polls: seeded poll is votable, new poll can be created and voted on.
    rid = c.send("polltargets", chat=dm["jid"], limit=10)
    resp = c.wait(rid)
    assert resp["ok"] and resp.get("polls"), resp
    poll = resp["polls"][0]
    assert poll.get("options") == ["Pizza", "Sushi"], poll
    rid = c.send("vote", chat=dm["jid"], message_id=poll["id"],
                 options=["Sushi"])
    resp = c.wait(rid)
    assert resp["ok"], resp
    rid = c.send("poll", chat=dm["jid"], text="When?",
                 options=["Now", "Later"], max_selections=1)
    resp = c.wait(rid)
    assert resp["ok"], resp

    # Star an existing message, then list starred.
    rid = c.send("star", chat=dm["jid"], message_id="mock-a1")
    resp = c.wait(rid)
    assert resp["ok"], resp
    rid = c.send("starred", chat=dm["jid"], limit=10)
    resp = c.wait(rid)
    assert resp["ok"] and any(m["id"] == "mock-a1" for m in resp["messages"]), resp

    # Location and contact cards become stored messages.
    rid = c.send("location", chat=dm["jid"], lat=52.370216, lng=4.895168,
                 text="Example Cafe")
    resp = c.wait(rid)
    assert resp["ok"], resp
    rid = c.send("contact", chat=dm["jid"], text="Alice Example",
                 phone="+15551230001")
    resp = c.wait(rid)
    assert resp["ok"], resp

    # Pin the DM chat; it should sort first afterwards.
    rid = c.send("pinchat", chat=dm["jid"])
    resp = c.wait(rid)
    assert resp["ok"], resp
    rid = c.send("chats")
    resp = c.wait(rid)
    assert resp["ok"] and resp["chats"][0]["jid"] == dm["jid"], resp
    assert resp["chats"][0].get("pinned"), resp

    # Export in JSON format.
    rid = c.send("export", chat=dm["jid"], format="json")
    resp = c.wait(rid)
    assert resp["ok"] and resp["name"].endswith(".json"), resp
    with open(resp["name"]) as f:
        assert "integration test" in f.read()

    # Channel follow validates the link shape, then refuses in mock mode.
    rid = c.send("follow", text="https://example.com/channel/abc")
    resp = c.wait(rid)
    assert not resp["ok"], resp
    rid = c.send("follow",
                 text="https://whatsapp.com/channel/0029Va7NyK0KwqSa2TL4tY3F")
    resp = c.wait(rid)
    assert not resp["ok"] and "mock" in resp["error"], resp

    rid = c.send("quit")
    resp = c.wait(rid)
    assert resp["ok"], resp

    c.close()
    print("mock protocol test: ok")


if __name__ == "__main__":
    main()
