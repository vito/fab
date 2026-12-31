"""A Tangled of its own: its API, a knot with others' repositories, the owner's
and his forks, and his account server, each on the port it is known by. /log
has every request with what it was sent, /state?repo=<DID> what a repository
has, team.test/core unless told, and /set?<key>=<value> changes how it behaves:
login=no refuses a login, password=<p> all but that one, patch=no a version,
patch=lost takes one and doesn't answer, and topic=<commit> is that branch's.
Where there is a /repos/repo.git, that is the Git repository of them all."""

import json
import os
import subprocess
import threading
import time
from collections import defaultdict
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qsl, urlsplit

ME, TEAM = "did:plc:meeeeeeeeeeeeeeeeeeeeeee", "did:plc:teammmmmmmmmmmmmmmmmmmmm"
REPO, FORK = "did:plc:repoooooooooooooooooooo", "did:plc:forkkkkkkkkkkkkkkkkkkkk"
TICKET, PATCH = "org.tangled.track.ticket", "org.tangled.review.patch"
PORTS = {8001: "api", 8002: "knot", 8003: "pds"}
people = {ME: "alice.test", TEAM: "team.test"}
repos = {REPO: (TEAM, "core"), FORK: (ME, "core-fork")}
forks = {REPO: [FORK]}
# Whose, with the owner of each fork of it.
for name, owner, forked in [("own", ME, []), ("tool", ME, [ME]), ("bare", TEAM, [TEAM]), ("twice", TEAM, [ME, ME])]:
    did = "did:plc:" + name.ljust(23, "x")
    repos[did] = (owner, name)
    forks[did] = [did[:-1] + str(n + 2) for n in range(len(forked))]
    repos.update({f: (who, f"{name}-{n + 1}") for n, (f, who) in enumerate(zip(forks[did], forked))})
tickets, patches = defaultdict(dict), defaultdict(list)  # by repository
attested, log, behaviour = [], [], {}
lock = threading.Lock()
serial = 0


def cid():
    """A new one, valid as far as anyone here looks."""
    global serial
    serial += 1
    alphabet = "abcdefghijklmnopqrstuvwxyz234567"
    return "bafyreiagkv3nmvztheqo22rgqp5sq5x62oqzh7in2fubinjtysz5wll" + alphabet[serial // 32 % 32] + alphabet[serial % 32] + "a"


def jwt():
    import base64

    part = lambda value: base64.urlsafe_b64encode(json.dumps(value).encode()).decode().rstrip("=")
    return ".".join([part({"alg": "none", "typ": "JWT"}), part({"sub": ME, "iss": ME, "exp": int(time.time()) + 3600, "iat": int(time.time())}), "c2ln"])


def view(did):
    owner, name = repos[did]
    return {
        "uri": f"at://{did}/org.tangled.repo.manifest/self", "cid": cid(), "knot": "knot.test", "defaultBranch": "main",
        "git": {"defaultBranch": "main", "isEmpty": False, "languages": []},
        "value": {"$type": "org.tangled.repo.manifest", "createdAt": "2026-01-01T00:00:00Z", "contributionPolicy": "anyone",
                  "declaration": {"$type": "org.tangled.repo.manifest#declaration", "name": name, "owner": owner}},
    }


def ticket_uri(repo, key):
    return f"at://{repo}/{TICKET}/{key}"


class Refused(Exception):
    pass


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *_):
        pass

    def answer(self, status, body):
        raw = json.dumps(body).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def handle_any(self):
        url = urlsplit(self.path)
        if url.path.endswith(("/info/refs", "/git-receive-pack", "/git-upload-pack")):
            return self.git(url)
        query = dict(parse_qsl(url.query, keep_blank_values=True))
        body = self.rfile.read(int(self.headers.get("Content-Length") or 0)).decode()
        with lock:
            if url.path == "/log":
                return self.answer(200, log)
            if url.path == "/state":
                of = query.get("repo", REPO)
                return self.answer(200, {"tickets": tickets[of], "patches": patches[of], "attested": attested})
            if url.path == "/set":
                behaviour.update(query)
                return self.answer(200, {})
            server = PORTS[self.server.server_port]
            method = url.path.removeprefix("/xrpc/")
            log.append({"server": server, "method": method, "auth": self.headers.get("Authorization") or "", "sent": url.query + body})
            try:
                found = getattr(self, server)(method, query, json.loads(body or "null"))
            except Refused as why:
                return self.answer(400, {"error": "InvalidRequest", "message": str(why)})
        if found is None:
            return self.answer(404, {"error": "RecordNotFound", "message": "record not found"})
        if found == "lost":
            self.close_connection = True
            return self.connection.close()
        if isinstance(found, tuple):
            return self.answer(*found)
        self.answer(200, found)

    do_GET = do_POST = handle_any

    def git(self, url):
        """At /<handle>/<name>. Anyone reads. A push takes some login."""
        auth = self.headers.get("Authorization") or ""
        with lock:
            log.append({"server": PORTS[self.server.server_port], "method": url.path.split("/", 3)[3], "auth": auth, "sent": self.path})
        body = b""
        if self.headers.get("Transfer-Encoding") == "chunked":
            while size := int(self.rfile.readline().split(b";")[0], 16):
                body += self.rfile.read(size)
                self.rfile.readline()
            self.rfile.readline()
        else:
            body = self.rfile.read(int(self.headers.get("Content-Length") or 0))
        if "receive-pack" in self.path and not auth:
            self.send_response(401)
            self.send_header("WWW-Authenticate", 'Basic realm="knot"')
            self.send_header("Content-Length", "0")
            return self.end_headers()
        env = {
            "PATH": os.environ["PATH"], "GIT_PROJECT_ROOT": "/repos", "GIT_HTTP_EXPORT_ALL": "1", "REMOTE_USER": people[ME],
            "PATH_INFO": "/repo.git/" + url.path.split("/", 3)[3], "QUERY_STRING": url.query, "REQUEST_METHOD": self.command,
            "CONTENT_TYPE": self.headers.get("Content-Type", ""), "CONTENT_LENGTH": str(len(body)),
            "HTTP_CONTENT_ENCODING": self.headers.get("Content-Encoding", ""), "GIT_PROTOCOL": self.headers.get("Git-Protocol", ""),
        }
        out = subprocess.run(["git", "http-backend"], input=body, env=env, capture_output=True, check=True).stdout
        head, _, rest = out.partition(b"\r\n\r\n")
        headers = dict(line.split(": ", 1) for line in head.decode().split("\r\n"))
        self.send_response(int(headers.pop("Status", "200").split()[0]))
        for name, value in headers.items():
            self.send_header(name, value)
        self.send_header("Content-Length", str(len(rest)))
        self.end_headers()
        self.wfile.write(rest)

    def api(self, method, q, _):
        if method == "blue.microcosm.identity.resolveMiniDoc":
            for did, handle in people.items():
                if q["identifier"] in (did, handle):
                    return {"did": did, "handle": handle, "pds": "https://pds.test", "signing_key": "zQ3shv7XndH8fH73cXzXRw1Me2wj9ieCwsqGNe2VdjQFsVTM7"}
        if method == "org.tangled.repo.getRepoByRepoDid":
            return view(q["repoDid"]) if q["repoDid"] in repos else None
        if method.endswith(".getRepoByName"):
            for did, (owner, name) in repos.items():
                if q["name"] == name and q["owner"] in (owner, people[owner]):
                    return view(did)
        if method == "org.tangled.repo.listForks":
            return {"items": [view(fork) for fork in forks.get(q["subject"], [])]}
        if method == "org.tangled.temp.git.getRef":
            by = {"name": "a", "email": "a@example.org", "when": "2026-01-01T00:00:00Z"}
            return {"name": q["ref"], "oid": "c" * 40, "message": "base", "author": by, "totalCommits": 1}
        if method == "org.tangled.temp.git.listBranches":
            return {"branches": [{"name": "topic", "oid": behaviour.get("topic", "")}]}
        if method == "org.tangled.temp.git.getMergeBase":
            return {"commit": q["base"]}
        if method == "org.tangled.track.getTicketView":
            repo, key = q["uri"].split("/")[2], q["uri"].split("/")[-1]
            if key in tickets[repo]:
                t = tickets[repo][key]
                who = {"did": ME, "handle": people[ME]}
                return {"uri": q["uri"], "cid": t["cid"], "author": who, "createdAt": t["value"]["createdAt"], **{k: t["value"][k] for k in ("title", "body", "state", "targetBranch")}}
        if method == "org.tangled.temp.review.listPatches":
            repo, key = q["ticket"].split("/")[2], q["ticket"].split("/")[-1]
            mine = [p for p in patches[repo] if p["value"]["ticket"] == key]
            if q.get("order") == "desc":
                mine.reverse()
            return {"items": mine[: int(q.get("limit") or 100)], "total": len(mine)}
        if method == "org.tangled.search.query":
            hits = [{"uri": ticket_uri(q["repo"], k), "cid": t["cid"], "value": t["value"], "author": ME} for k, t in tickets[q["repo"]].items()]
            return {"hits": hits[::-1], "total": len(hits)}

    def knot(self, method, q, sent):
        repo = (sent or q)["repo"]
        held, versions = tickets[repo], patches[repo]
        if method == "com.atproto.repo.listRecords":
            return {"records": versions if q["collection"] == PATCH else []}
        if method == "com.atproto.repo.getRecord":
            t = held.get(q["rkey"])
            return t and {"uri": ticket_uri(repo, q["rkey"]), **t}
        if method == "com.atproto.repo.createRecord":
            key = str(len(held) + 1)
            held[key] = {"cid": cid(), "value": {**sent["record"], "x-tngl-editor": ME}}
            return {"uri": ticket_uri(repo, key), "cid": held[key]["cid"]}
        if method == "com.atproto.repo.putRecord":
            key = sent["rkey"]
            t = held[key]
            if {**sent["record"], "x-tngl-editor": ME} == t["value"]:
                return 409, {"error": "Conflict", "message": f"ticket at {ticket_uri(repo, key)} is already {t['value']['state']}"}
            held[key] = {"cid": cid(), "value": {**sent["record"], "x-tngl-editor": ME}}
            return {"uri": ticket_uri(repo, key), "cid": held[key]["cid"]}
        if method == "com.atproto.repo.deleteRecord":
            return 403, {"error": "Forbidden", "message": "only the repository's own people may delete a ticket"}
        if method == "org.tangled.review.submitPatch":
            if behaviour.get("patch") == "no":
                raise Refused("the head commit is not on the source branch")
            p = sent["patch"]
            source = {"$type": PATCH + "#source", "repo": p["sourceRepo"], "branch": p["sourceBranch"]}
            value = {"$type": PATCH, "ticket": p["ticket"], "base": p["base"], "head": p["head"], "source": source,
                     "createdAt": f"2026-01-01T00:00:{len(versions):02}Z", "x-tngl-editor": ME}
            uri, new = f"at://{repo}/{PATCH}/{len(versions)}", cid()
            versions.append({"uri": uri, "cid": new, "value": value})
            if behaviour.pop("patch", "") == "lost":
                return "lost"
            return {"uri": uri, "cid": new}

    def pds(self, method, q, sent):
        if method == "/" + ME:  # his public record, as plc.directory has it
            return {"id": ME, "alsoKnownAs": ["at://" + people[ME]], "service": [{"id": "#atproto_pds", "serviceEndpoint": "https://pds.test"}]}
        if method == "com.atproto.server.createSession":
            if behaviour.get("login") == "no" or behaviour.get("password", sent["password"]) != sent["password"]:
                return 401, {"error": "AuthenticationRequired", "message": "Invalid identifier or password"}
            return {"did": ME, "handle": people[ME], "accessJwt": jwt(), "refreshJwt": jwt(), "active": True}
        if method == "com.atproto.server.getSession":
            return {"did": ME, "handle": people[ME], "active": True}
        if method == "com.atproto.server.getServiceAuth":
            return {"token": jwt()}
        if method == "com.atproto.repo.putRecord":
            attested.append(sent)
            return {"uri": f"at://{ME}/{sent['collection']}/{sent['rkey']}", "cid": cid()}
        return {}


servers = [ThreadingHTTPServer(("", port), Handler) for port in PORTS]
for s in servers[1:]:
    threading.Thread(target=s.serve_forever, daemon=True).start()
servers[0].serve_forever()
