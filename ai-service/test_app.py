import app as ai


def client():
    return ai.app.test_client()


def test_classify_dns():
    assert "DNS" in ai.classify_error("dial tcp: lookup payments.opspulse.invalid: no such host")


def test_classify_server_error():
    assert "HTTP 503" in ai.classify_error("HTTP 503")


def test_classify_timeout():
    assert "Timeout" in ai.classify_error("context deadline exceeded (Client.Timeout exceeded)")


def test_release_notes_fallback_when_llm_down(monkeypatch):
    deploys = [{"service": "backend", "version": "v1.1.0", "commit_sha": "0a1b2c3d", "status": "failed", "message": "Add uptime"}]
    monkeypatch.setattr(ai, "backend_get", lambda path, params=None: deploys)
    monkeypatch.setattr(ai, "ask_llm", lambda prompt: None)

    resp = client().post("/api/ai/release-notes", json={})
    body = resp.get_json()
    assert resp.status_code == 200
    assert body["source"] == "fallback"
    assert "backend v1.1.0 (0a1b2c3) [FAILED]: Add uptime" in body["text"]


def test_uses_llm_answer_when_available(monkeypatch):
    monkeypatch.setattr(ai, "backend_get", lambda path, params=None: [
        {"id": 1, "ok": False, "status_code": 503, "latency_ms": 40, "error": "HTTP 503", "checked_at": "now"}
    ])
    monkeypatch.setattr(ai, "ask_llm", lambda prompt: "The server returns 503.")

    body = client().post("/api/ai/explain/1").get_json()
    assert body["source"] == "llm"
    assert body["text"] == "The server returns 503."


def test_backend_404_is_passed_through(monkeypatch):
    def not_found(path, params=None):
        raise ai.BackendError(404, "not found")

    monkeypatch.setattr(ai, "backend_get", not_found)
    assert client().post("/api/ai/postmortem/99").status_code == 404
