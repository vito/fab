"""Only in the isolated changeModel check. The engine calls this fake provider."""
import json
import os
import signal
import subprocess
import sys
import time
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
from urllib.parse import quote
from urllib.request import Request, urlopen
from urllib.error import HTTPError, URLError


class Provider(BaseHTTPRequestHandler):
    calls = []

    def do_GET(self):
        self.send_response(200)
        self.end_headers()
        self.wfile.write(json.dumps(self.calls).encode())

    def do_POST(self):
        data = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
        self.calls.append([self.path, data['model'], data.get('reasoning'), data.get('messages')])
        if self.path.startswith('/old/'):
            self.send_error(400, 'synthetic provider failure')
            return
        if len(self.calls) == 2:
            # Use the retained builder's real tools to park for an answer.
            name = next(t['function']['name'] for t in data['tools'] if t['function']['name'].endswith('writeNote'))
            args = dict(id='pick', kind='QUESTION', text='Which?', blocking=True,
                        options=['alpha', 'beta'], recommended='alpha')
            delta = dict(tool_calls=[dict(index=0, id='call_pick', type='function',
                                          function=dict(name=name, arguments=json.dumps(args)))])
            finish = 'tool_calls'
        else:
            delta, finish = dict(content='Fixture reply'), 'stop'
        self.send_response(200)
        self.send_header('Content-Type', 'text/event-stream')
        self.end_headers()
        for d, reason in [(dict(role='assistant', **delta), None), ({}, finish)]:
            chunk = dict(id='fixture', object='chat.completion.chunk', created=1, model=data['model'],
                         choices=[dict(index=0, delta=d, finish_reason=reason)])
            self.wfile.write(f'data: {json.dumps(chunk)}\n\n'.encode())
        self.wfile.write(b'data: [DONE]\n\n')


if sys.argv[1:] == ['provider']:
    HTTPServer(('', 8080), Provider).serve_forever()

assert os.environ['FAB_HOME'] == '/tmp/change-model' and not Path('/tmp/change-model').exists()
api = 'http://127.0.0.1:7070/v1/'
ws = api + 'workstreams/switch'
provider = 'http://provider:8080/'


def call(url, body=None):
    try:
        data = json.dumps(body).encode() if body is not None else None
        with urlopen(Request(url, data, {'Content-Type': 'application/json'}), timeout=65) as r:
            return json.load(r)
    except HTTPError as e:
        raise AssertionError(e.read()) from e


def serve():
    proc = subprocess.Popen(['dagger', 'api', 'with-session', 'sh', '-c',
                             'echo $$ >/tmp/server; exec fab serve --tick 0 --tick-deliver 0 --listen 127.0.0.1:7070'])
    for _ in range(90):
        try:
            call(api + 'workstreams')
            return proc
        except URLError:
            time.sleep(1)
    raise AssertionError('no server')


def wait(test):
    for _ in range(120):
        detail = call(ws)
        if test(detail):
            return detail
        if _ > 8 and failed(detail):
            break
        time.sleep(1)
    raise AssertionError((detail['workstream'], detail['state'].get('failure'), len(call(provider))))


def save(choice, count):
    before = call(ws)
    keys = ['model', 'provider', 'effort']
    expected = {k: before['workstream'].get(k, '') for k in keys}
    call(ws + '/model', dict(expected=expected, choice=choice))
    after = call(ws)
    for row in [after['workstream'], after['state']['workstream']]:
        assert all(row.get(k, '') == choice.get(k, '') for k in keys), row
    assert after['questions'] == before['questions']
    assert after['state'].get('failure') == before['state'].get('failure')
    assert after['workstream']['phase'] == before['workstream']['phase']
    assert [(a['handle'], a['state']) for a in after['agents']] == [(a['handle'], a['state']) for a in before['agents']]
    assert len(call(provider)) == count


def failed(d):
    return d['workstream']['phase'] == 'failed' and d['questions']


server = serve()
call(api + 'workstreams', dict(path='switch', title='Switch', brief='original-fixture-input',
                              repo='vito/fab', model='gpt-4.1'))
d = wait(failed)
assert d['agents'] and d['agents'][0]['state'] == 'FAILED', d['state']['failure']
h = d['agents'][0]['handle']
assert call(provider)[0][0].startswith('/old/')
# No new factory code is required in the existing holder.
info = Path('/tmp/change-model/sessions/switch.json')
original = info.read_bytes()
os.kill(int(Path('/tmp/server').read_text()), signal.SIGTERM)
server.wait(timeout=60)
server = serve()
assert info.read_bytes() == original
route = dict(model='fixture-model', provider='openrouter')
save(dict(**route, effort='high'), 1)
call(api + 'questions/' + quote(d['questions'][0]['id'], safe='') + '/answer', {'answer': 'Retry'})
d = wait(lambda d: d['workstream'].get('waitingOn'))
assert d['agents'][0]['handle'] == h and d['agents'][0]['state'] == 'IDLE'
path, model, reasoning, messages = call(provider)[1]
assert path.startswith('/new/') and model == 'fixture-model' and reasoning == {'effort': 'high'}
for marker in ('original-fixture-input', 'The owner asked you to try again'):
    assert json.dumps(messages).count(marker) == 1, marker
print('Failed → Save → Retry: same holder and handle; one copy of input and guidance')
save(dict(**route, effort='none'), 3)
call(api + 'notes/switch%2Fpick/answer', {'answer': 'alpha-fixture-answer'})
d = wait(failed)  # no handoff from the synthetic assistant
_, model, reasoning, messages = call(provider)[3]
assert model == 'fixture-model' and reasoning == {'effort': 'none'}
assert len(d['agents']) == 1 and json.dumps(messages).count('alpha-fixture-answer') == 1
print('Idle → effort only → answer: same builder, one answer')
save({}, 4)
call(ws + '/steer', {'text': 'reset-check'})
wait(lambda d: failed(d) and len(call(provider)) == 5)
assert call(provider)[4][1:3] == ['fixture-default', {'effort': 'medium'}]
call(api + 'agents/' + h + '/stop', {})
wait(lambda d: d['agents'][0]['state'] == 'STOPPED')
save(route, 5)
call(ws + '/steer', {'text': 'replacement-check'})
d = wait(lambda d: failed(d) and len(d['agents']) == 2)
assert d['state']['agents'][0]['handle'] != h
calls = call(provider)
assert len(calls) == 6 and calls[5][1:3] == ['fixture-model', {'effort': 'medium'}]
assert json.dumps(calls[5][3]).count('replacement-check') == 1
print('Reset on retained builder; Stop → Save → Steer: new builder, inherited effort')
