"""Isolated fault proxy. Lose requests before and after a real demo commit."""

import json
import subprocess
import time
from collections import Counter
from http.client import HTTPConnection
from http.server import BaseHTTPRequestHandler, HTTPServer


reviews = '/v1/workstreams/test%2Fgate/reviews'
attempts = Counter()
first = {}


def request(method, path, body=None):
    conn = HTTPConnection('127.0.0.1', 7071, timeout=5)
    try:
        content_type = 'application/octet-stream' if path.startswith('/v1/note-uploads/') else 'application/json'
        conn.request(method, path, body, {'Content-Type': content_type})
        response = conn.getresponse()
        return response.status, response.read()
    finally:
        conn.close()


def start():
    process = subprocess.Popen(['fab', 'serve', '--demo', '--demo-prompts=false',
                                '--demo-scopes=false', '--listen', '127.0.0.1:7071'])
    for _ in range(100):
        try:
            if request('GET', '/v1/workstreams')[0] == 200:
                return process
        except ConnectionRefusedError:
            time.sleep(.05)
    raise RuntimeError('demo did not start')


class Proxy(BaseHTTPRequestHandler):
    protocol_version = 'HTTP/1.1'  # send 100 Continue before reading large requests

    def handle_request(self):
        self.close_connection = True
        try:
            result = self.inject()
        except Exception as err:
            result = 400, repr(err).encode()
        if result is not None:
            status, data = result
            self.send_response(status)
            self.end_headers()
            self.wfile.write(data)
        # Otherwise close without sending even a status line (curl 52).

    do_POST = do_GET = handle_request

    def inject(self):
        global process
        assert self.headers['Host'] == 'localhost'
        body = self.rfile.read(int(self.headers.get('Content-Length', 0)))
        if self.path == '/verify':
            assert attempts == {'register': 3, 'submit': 2, 'note': 2, 'upload': 2,
                                'read': 2, 'steer': 1, 'conflict': 1}, attempts
            journals = json.loads(request('GET', reviews)[1])
            assert len(journals) == 1
            entries = journals[0]['entries']
            assert len(entries) == 1 and entries[0]['actor'] == 'one'
            assert len(json.loads(request('GET', '/v1/notes/probe')[1])['history']) == 1
            history = json.loads(request('GET', '/v1/notes/upload')[1])['history']
            assert len(history) == 1 and history[0]['files'][0]['size'] == 2 << 20
            return 200, b'ok'
        if self.path == reviews:
            kind = 'register' if json.loads(body)['head'] == 'abc' else 'conflict'
        elif self.path.startswith(reviews + '/'):
            kind = 'submit'
        elif self.path.startswith('/v1/notes/') and self.command == 'POST':
            kind = 'note'
        elif self.path.startswith('/v1/note-uploads/'):
            assert self.headers['Content-Type'] == 'application/octet-stream'
            assert self.headers['Expect'] == '100-continue'
            assert body.partition(b'\n')[2] == bytes(2 << 20)
            kind = 'upload'
        elif self.path == '/v1/notes/probe':
            kind = 'read'
        else:
            assert self.path.endswith('/steer')
            kind = 'steer'
        attempts[kind] += 1
        n = attempts[kind]
        assert first.setdefault(kind, (self.path, body)) == (self.path, body)
        if kind == 'read' and n == 1:
            return 503, b'not part of the successful response'
        if kind == 'register' and n == 1:
            return None  # before registration
        if kind == 'register' and n == 3:
            process = start()
        status, data = request(self.command, self.path, body)
        if kind == 'conflict':
            return status, data
        assert 200 <= status < 300, status
        if kind == 'register':
            if n == 2:
                self.server.grants = data
                process.terminate()
                assert process.wait(timeout=5) == 0
                return None
            assert data == self.server.grants
        if n == 1 and kind in ('submit', 'note', 'upload', 'steer'):
            return None
        return status, data


process = start()
assert request('POST', '/v1/workstreams', b'{"title":"Probe","path":"test/gate"}')[0] == 201
HTTPServer(('', 7070), Proxy).serve_forever()
