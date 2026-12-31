# What the delivery tools need of fab: the last receipt of each write, and the
# pull requests a step has recorded. POST /recorded is such a step. With
# POST /forget, fab stops before it hears how a write went.
import http.server
import json

prs = []
receipts = {}
order = 0
since = 0
diffs = []
forget = False


class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path == "/journal":
            return self.answer(200, {"receiptSeq": order, "receipts": self.after(0), "diffs": diffs})
        if self.path == "/pending":
            return self.answer(200, {"receiptSeq": order, "receipts": self.after(since)})
        self.answer(200, [])

    def do_POST(self):
        global prs, order, since, forget
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])) or b"null")
        op = self.path.rsplit("/", 1)[-1]
        if op == "recorded":
            prs, since, forget = body["prs"], body["receiptSeq"], False
            return self.answer(200, "ok")
        if op == "forget":
            forget = True
            return self.answer(200, "ok")
        if op == "inventory":
            return self.answer(200, json.dumps({"attempt": "1:0", "prs": prs, "receipts": self.after(since)}))
        if op == "diff":
            diffs.append(body["diff"])
        elif body.get("receipt"):
            receipt = body["receipt"]
            if forget and receipt.get("observed"):
                return self.answer(409, {"error": "fab stopped"})
            order += 1
            receipts[receipt["key"]] = dict(receipt, attempt=body["attempt"], sequence=order)
        self.answer(200, "accepted")

    def after(self, seq):
        return sorted((r for r in receipts.values() if r["sequence"] > seq), key=lambda r: r["sequence"])

    def answer(self, status, value):
        data = json.dumps(value).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)


http.server.ThreadingHTTPServer(("", 7070), Handler).serve_forever()
