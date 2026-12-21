"""Disposable, stateless API for synthetic proposal turns, not a validator."""
import json
from http.server import BaseHTTPRequestHandler, HTTPServer
from urllib.parse import unquote, urlsplit

with open('/scenario.json') as f:
    scenario = json.load(f)


class Fixture(BaseHTTPRequestHandler):
    def reply(self, data, status=200):
        self.send_response(status)
        self.end_headers()
        self.wfile.write(json.dumps(data).encode())

    def do_GET(self):
        path = unquote(urlsplit(self.path).path)
        if path.startswith('/v1/notes/'):
            note = scenario.get('notes', {}).get(path.removeprefix('/v1/notes/'))
            if not note:
                return self.reply({'error': 'not found'}, 404)
            return self.reply({'note': note})
        key = path.split('/')[-1]
        if key == 'brief':
            return self.reply({'brief': f"BRIEF · {scenario['scope']} · No applicable decisions or open work."})
        self.reply({key: []})

    def do_POST(self):
        self.rfile.read(int(self.headers['Content-Length']))
        self.reply({'version': 'v1', 'receipt': 'Recorded.'})


HTTPServer(('', 7070), Fixture).serve_forever()
