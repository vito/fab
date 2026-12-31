# Git over HTTP for a second forge. Any path serves the one repository, so a
# check can use a name no cache has seen; one with "private" in it always asks
# for a login, and one with "~renamed" isn't there. GET /requests lists every
# other request and the login it sent.
import base64
import http.server
import json
import os
import subprocess

seen = []


class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path == "/requests":
            return self.answer(200, [("Content-Type", "application/json")], json.dumps(seen).encode())
        kind, _, sent = self.headers.get("Authorization", "").partition(" ")
        login = base64.b64decode(sent).decode() if kind == "Basic" else kind + sent
        seen.append({"path": self.path, "login": login})
        if "private" in self.path:
            return self.answer(401, [("WWW-Authenticate", 'Basic realm="forge"')], b"")
        if "~renamed" in self.path:
            return self.answer(404, [], b"")
        path, _, query = self.path.partition("?")
        service = "/info/refs" if path.endswith("/info/refs") else "/git-upload-pack"
        body = self.body()
        env = {
            "PATH": os.environ["PATH"],
            "GIT_PROJECT_ROOT": "/repos",
            "GIT_HTTP_EXPORT_ALL": "1",
            "PATH_INFO": "/repo.git" + service,
            "QUERY_STRING": query,
            "REQUEST_METHOD": self.command,
            "CONTENT_TYPE": self.headers.get("Content-Type", ""),
            "CONTENT_LENGTH": str(len(body)),
            "HTTP_CONTENT_ENCODING": self.headers.get("Content-Encoding", ""),
            "GIT_PROTOCOL": self.headers.get("Git-Protocol", ""),
        }
        out = subprocess.run(["git", "http-backend"], input=body, env=env, capture_output=True, check=True).stdout
        head, _, rest = out.partition(b"\r\n\r\n")
        headers = [tuple(line.split(": ", 1)) for line in head.decode().split("\r\n")]
        status = next((int(v.split()[0]) for k, v in headers if k == "Status"), 200)
        self.answer(status, [h for h in headers if h[0] != "Status"], rest)

    do_POST = do_GET

    def body(self):
        if self.headers.get("Transfer-Encoding", "") != "chunked":
            return self.rfile.read(int(self.headers.get("Content-Length") or 0))
        out = b""
        while size := int(self.rfile.readline().split(b";")[0], 16):
            out += self.rfile.read(size)
            self.rfile.readline()
        self.rfile.readline()
        return out

    def answer(self, status, headers, body):
        self.send_response(status)
        for k, v in headers:
            self.send_header(k, v)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


http.server.ThreadingHTTPServer(("", 80), Handler).serve_forever()
