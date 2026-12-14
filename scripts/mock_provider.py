"""A fake LLM provider for testing tep-proxy without spending money.

Serves POST /v1/messages (Anthropic format) and POST /v1/chat/completions (OpenAI format), streaming and non-streaming,
and always reports the same made-up usage. It echoes the model name from the request, so use a model name that has a row
in your prices file (for example claude-haiku-5-5). Run:  python scripts/mock_provider.py   (listens on 127.0.0.1:9099)
"""
import http.server
import json

# total input = 20000 + 60000 + 10000 = 90000 tokens (below the 100000 long-context threshold of claude-haiku-5-5)
INPUT, CACHE_READ, CACHE_CREATE, OUTPUT = 20000, 60000, 10000, 2000


class Handler(http.server.BaseHTTPRequestHandler):
    def _send(self, ctype, data):
        self.send_response(200)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers.get("Content-Length", 0))) or b"{}")
        model = body.get("model", "claude-haiku-5-5")
        stream = bool(body.get("stream"))
        if self.path.endswith("/v1/messages"):
            usage = {"input_tokens": INPUT, "cache_read_input_tokens": CACHE_READ,
                     "cache_creation_input_tokens": CACHE_CREATE, "output_tokens": OUTPUT, "service_tier": "standard"}
            if stream:
                start = {"type": "message_start", "message": {"model": model, "usage": dict(usage, output_tokens=1)}}
                delta = {"type": "message_delta", "delta": {"stop_reason": "end_turn"}, "usage": {"output_tokens": OUTPUT}}
                text = "event: message_start\ndata: %s\n\nevent: message_delta\ndata: %s\n\n" % (json.dumps(start), json.dumps(delta))
                return self._send("text/event-stream", text.encode())
            msg = {"id": "msg_mock", "type": "message", "role": "assistant", "model": model,
                   "content": [{"type": "text", "text": "mock reply"}], "stop_reason": "end_turn", "usage": usage}
            return self._send("application/json", json.dumps(msg).encode())
        if self.path.endswith("/v1/chat/completions"):
            usage = {"prompt_tokens": INPUT + CACHE_READ, "completion_tokens": OUTPUT,
                     "prompt_tokens_details": {"cached_tokens": CACHE_READ}}
            if stream:
                chunk = {"id": "c1", "model": model, "service_tier": "default", "choices": [{"delta": {"content": "mock"}}], "usage": None}
                parts = "data: %s\n\n" % json.dumps(chunk)
                if (body.get("stream_options") or {}).get("include_usage"):
                    parts += "data: %s\n\n" % json.dumps({"id": "c1", "model": model, "service_tier": "default", "choices": [], "usage": usage})
                return self._send("text/event-stream", (parts + "data: [DONE]\n\n").encode())
            msg = {"id": "c1", "model": model, "service_tier": "default",
                   "choices": [{"message": {"role": "assistant", "content": "mock reply"}}], "usage": usage}
            return self._send("application/json", json.dumps(msg).encode())
        self.send_error(404)

    def log_message(self, *args):  # keep the console quiet (no request bodies are printed)
        pass


if __name__ == "__main__":
    print("mock provider listening on http://127.0.0.1:9099 (Anthropic /v1/messages and OpenAI /v1/chat/completions)")
    http.server.ThreadingHTTPServer(("127.0.0.1", 9099), Handler).serve_forever()
