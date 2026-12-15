"""OpsPulse AI service.

Three tasks: release notes from deployments, postmortem drafts for incidents,
and plain-English explanations of failing uptime checks.

It asks Ollama first. If Ollama is down or slow, it answers with rule-based
text instead, so the dashboard keeps working without the model.
"""
import logging
import os
import re
import time

import requests
from flask import Flask, jsonify, request
from prometheus_client import CONTENT_TYPE_LATEST, Counter, Histogram, generate_latest

BACKEND_URL = os.getenv("BACKEND_URL", "http://backend:8080").rstrip("/")
OLLAMA_URL = os.getenv("OLLAMA_URL", "http://ollama:11434").rstrip("/")
OLLAMA_MODEL = os.getenv("OLLAMA_MODEL", "llama3.2:1b")
OLLAMA_TIMEOUT = float(os.getenv("OLLAMA_TIMEOUT", "120"))

logging.basicConfig(level=logging.INFO, format="%(asctime)s %(levelname)s %(name)s %(message)s")
log = logging.getLogger("ai-service")

app = Flask(__name__)

AI_REQUESTS = Counter(
    "opspulse_ai_requests_total", "AI requests by task and answer source (llm/fallback)", ["task", "source"]
)
AI_LATENCY = Histogram(
    "opspulse_ai_request_seconds", "Time to answer an AI request", ["task"],
    buckets=(0.1, 0.5, 1, 2, 5, 10, 30, 60, 120),
)


class BackendError(Exception):
    def __init__(self, status, message):
        super().__init__(message)
        self.status = status


@app.errorhandler(BackendError)
def handle_backend_error(exc):
    return jsonify({"error": str(exc)}), exc.status


def backend_get(path, params=None):
    try:
        resp = requests.get(f"{BACKEND_URL}{path}", params=params, timeout=10)
    except requests.RequestException as exc:
        raise BackendError(502, f"backend unreachable: {exc}") from exc
    if resp.status_code == 404:
        raise BackendError(404, "not found")
    if not resp.ok:
        raise BackendError(502, f"backend returned HTTP {resp.status_code}")
    return resp.json()


def ask_llm(prompt):
    """Return the model's answer, or None when Ollama is unavailable."""
    try:
        resp = requests.post(
            f"{OLLAMA_URL}/api/generate",
            json={
                "model": OLLAMA_MODEL,
                "prompt": prompt,
                "stream": False,
                "options": {"temperature": 0.2, "num_predict": 350},
            },
            timeout=OLLAMA_TIMEOUT,
        )
        resp.raise_for_status()
        text = (resp.json().get("response") or "").strip()
        return text or None
    except (requests.RequestException, ValueError) as exc:
        log.warning("ollama unavailable, using fallback: %s", exc)
        return None


def reply(task, text, source, model=None):
    AI_REQUESTS.labels(task, source).inc()
    return jsonify({"task": task, "source": source, "model": model, "text": text})


def answer(task, prompt, fallback_text):
    started = time.monotonic()
    text = ask_llm(prompt)
    AI_LATENCY.labels(task).observe(time.monotonic() - started)
    if text:
        return reply(task, text, "llm", OLLAMA_MODEL)
    return reply(task, fallback_text, "fallback")


# ---------- formatting & rule-based fallbacks ----------

def format_deploy(d):
    line = f"{d['service']} {d['version']}"
    sha = (d.get("commit_sha") or "")[:7]
    if sha:
        line += f" ({sha})"
    if d.get("status") == "failed":
        line += " [FAILED]"
    if d.get("message"):
        line += f": {d['message']}"
    return line


def format_check(c):
    state = "OK" if c["ok"] else "FAIL"
    detail = c.get("error") or (f"HTTP {c['status_code']}" if c.get("status_code") else "")
    return f"{c['checked_at']} {state} {detail} ({c['latency_ms']} ms)".replace("  ", " ")


def classify_error(error):
    e = (error or "").lower()
    if not e:
        return "No error recorded."
    if "blocked: link-local" in e:
        return "Blocked by OpsPulse: link-local addresses such as the cloud metadata endpoint are not allowed."
    if "no such host" in e or "name resolution" in e or "server misbehaving" in e:
        return "DNS lookup failed: the domain does not resolve. Check the URL spelling and the DNS records."
    if "x509" in e or "certificate" in e or "tls" in e:
        return "TLS problem: the certificate is invalid, expired or does not match the domain."
    if "timeout" in e or "deadline exceeded" in e:
        return "Timeout: the server did not answer in time. Check whether it is overloaded or blocked by a firewall or security group."
    if "connection refused" in e:
        return "Connection refused: nothing is listening on that host and port. The service is probably down."
    match = re.search(r"http (\d{3})", e)
    if match:
        code = int(match.group(1))
        if code >= 500:
            return f"Server error (HTTP {code}): the app is reachable but failing. Check its logs and recent deploys."
        return f"Client error (HTTP {code}): the URL may be wrong, or the endpoint needs authentication."
    return "Unknown error. Check the service logs."


def postmortem_fallback(data):
    inc = data["incident"]
    deploys = data.get("suspect_deploys") or []
    checks = data.get("recent_checks") or []
    failed = [c for c in checks if not c["ok"]]

    ended = f"resolved {inc['resolved_at']}" if inc.get("resolved_at") else "still open"
    lines = [
        f"Postmortem draft: {inc['title']}",
        "",
        "Summary",
        f"- Service: {inc.get('service_name') or 'n/a'}, severity: {inc['severity']}",
        f"- Started {inc['started_at']}, {ended}",
        "",
        "Impact",
        "- To fill in: who was affected and for how long.",
        "",
        "Possible causes",
    ]
    if deploys:
        lines += [f"- Deployed shortly before: {format_deploy(d)}" for d in deploys]
    else:
        lines.append("- No deployments in the 2 hours before the incident.")
    if failed:
        lines.append(f"- Check error: {classify_error(failed[0].get('error'))}")
    lines += [
        "",
        "Action items",
        "- Confirm the root cause.",
        "- Add an alert or test that would have caught this earlier.",
    ]
    return "\n".join(lines)


# ---------- routes ----------

@app.get("/healthz")
def healthz():
    return jsonify({"status": "ok"})


@app.get("/metrics")
def metrics():
    return generate_latest(), 200, {"Content-Type": CONTENT_TYPE_LATEST}


@app.post("/api/ai/release-notes")
def release_notes():
    body = request.get_json(silent=True) or {}
    service = str(body.get("service") or "").strip()
    params = {"limit": 10}
    if service:
        params["service"] = service

    deploys = backend_get("/api/deploys", params)
    if not deploys:
        return reply("release_notes", "No deployments recorded yet.", "fallback")

    history = "\n".join(f"- {format_deploy(d)}" for d in deploys)
    prompt = (
        "You are a release manager. Write short, plain-English release notes for these deployments. "
        "Group them by service, call out failed deployments, use at most 8 bullet points, no preamble.\n\n"
        f"Deployments (latest first):\n{history}"
    )
    fallback = "Release notes (latest first):\n" + history
    return answer("release_notes", prompt, fallback)


@app.post("/api/ai/postmortem/<int:incident_id>")
def postmortem(incident_id):
    data = backend_get(f"/api/incidents/{incident_id}")
    inc = data["incident"]
    deploys = "\n".join(f"- {format_deploy(d)}" for d in data.get("suspect_deploys") or []) or "- none"
    checks = "\n".join(f"- {format_check(c)}" for c in data.get("recent_checks") or []) or "- none"
    prompt = (
        "You are an SRE writing a blameless postmortem draft. Use these sections: Summary, Impact, "
        "Timeline, Possible causes, Action items. Keep it under 250 words. Do not invent facts; "
        "write 'unknown' where data is missing.\n\n"
        f"Incident: {inc['title']} (severity {inc['severity']}, status {inc['status']})\n"
        f"Service: {inc.get('service_name') or 'n/a'}\n"
        f"Started: {inc['started_at']}  Resolved: {inc.get('resolved_at') or 'not yet'}\n"
        f"Notes: {inc.get('notes') or 'none'}\n\n"
        f"Deployments in the 2 hours before:\n{deploys}\n\n"
        f"Recent uptime checks:\n{checks}"
    )
    return answer("postmortem", prompt, postmortem_fallback(data))


@app.post("/api/ai/explain/<int:service_id>")
def explain(service_id):
    checks = backend_get(f"/api/services/{service_id}/checks", {"limit": 10})
    if not checks:
        return reply("explain", "No checks recorded yet for this service.", "fallback")
    failed = [c for c in checks if not c["ok"]]
    if not failed:
        return reply("explain", f"The last {len(checks)} checks all passed. Nothing to explain.", "fallback")

    hint = classify_error(failed[0].get("error"))
    history = "\n".join(f"- {format_check(c)}" for c in checks)
    prompt = (
        "You are an SRE. In at most 3 short sentences, explain why this uptime check is failing "
        "and what to check first. Plain English, no preamble.\n\n"
        f"Recent checks (latest first):\n{history}\n\nRule-based hint: {hint}"
    )
    fallback = f"{hint}\n\n{len(failed)} of the last {len(checks)} checks failed."
    return answer("explain", prompt, fallback)
