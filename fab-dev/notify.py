"""Only in the isolated notify probes. The engine calls this fake provider."""
import json
import os
import re
import signal
import subprocess
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.error import HTTPError, URLError
from urllib.parse import quote
from urllib.request import Request, urlopen


# Each model request waits here until the script below says how to answer it,
# so a notification lands at a known point of a turn.
class Provider(BaseHTTPRequestHandler):
    calls, replies, changed = [], [], threading.Condition()

    def respond(self, body, kind='application/json'):
        self.send_response(200)
        self.send_header('Content-Type', kind)
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        self.respond(json.dumps(self.calls).encode())

    def do_POST(self):
        data = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
        with self.changed:
            if self.path == '/reply':
                self.replies.append(data)
                self.changed.notify_all()
                self.respond(b'{}')
                return
            n = len(self.calls)
            self.calls.append(data['messages'])
            assert self.changed.wait_for(lambda: len(self.replies) > n, 120)
            tool = self.replies[n]['tool']
        delta, finish = dict(content=f'reply {n}'), 'stop'
        if tool:
            name = next(t['function']['name'] for t in data['tools'] if t['function']['name'].split('_')[-1] == 'write')
            args = json.dumps(dict(filePath='probe.txt', contents=f'{n}'))
            delta['tool_calls'], finish = [dict(index=0, id=f'call_{n}', type='function', function=dict(name=name, arguments=args))], 'tool_calls'
        chunks = [dict(id='fixture', object='chat.completion.chunk', created=1, model=data['model'],
                       choices=[dict(index=0, delta=d, finish_reason=reason)])
                  for d, reason in [(dict(role='assistant', **delta), None), ({}, finish)]]
        self.respond(b''.join(f'data: {json.dumps(c)}\n\n'.encode() for c in chunks) + b'data: [DONE]\n\n', 'text/event-stream')


if sys.argv[1:] == ['provider']:
    ThreadingHTTPServer(('', 8080), Provider).serve_forever()

passive = os.environ['PASSIVE'] == '1'
assert os.environ['FAB_HOME'] == '/tmp/notify' and not Path('/tmp/notify').exists()
api = 'http://127.0.0.1:7070/v1/'
ws = api + 'workstreams/notify'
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


def until(what, test):
    for _ in range(120):
        if got := test():
            return got
        time.sleep(1)
    raise AssertionError((what, call(ws)['agents'], call(ws)['notifications'], len(call(provider))))


def requests(n):
    """The nth model request, once made. None beyond it may exist."""
    calls = until(f'request {n}', lambda: len(c := call(provider)) >= n and c)
    assert len(calls) == n, len(calls)
    return calls[-1]


def told(messages):
    """The ids of the notifications in a request, in order, however often."""
    said = [json.dumps(m['content']) for m in messages if m['role'] == 'user']
    return [int(i) for m in said for i in re.findall(r'<owner-notification id=\\+"(\d+)', m)]


def reply(tool):
    call(provider + 'reply', dict(tool=tool))


def notify(text):
    sent = call(api + 'notifications', dict(workstreams=['notify'], text=text))
    assert not sent['skipped'], sent
    return sent['notifications'][0]['id']


def has(handle):
    """Which notifications fab says are in the agent's context, and whether from its opening."""
    return {n['id']: d['opening'] for n in call(ws)['notifications'] for d in n['deliveries'] if d['handle'] == handle}


def state(handle):
    return next(a['state'] for a in call(ws)['agents'] if a['handle'] == handle)


def resting(want, handle, count):
    """For longer than a poll, nobody wakes and no request is made."""
    until(want, lambda: state(handle) == want)
    for _ in range(12):
        assert state(handle) == want and len(call(provider)) == count
        time.sleep(1)


server = serve()
call(api + 'workstreams', dict(path='notify', title='Notify', brief='notify-fixture-brief', repo='vito/fab',
                               models=dict(build=dict(model='gpt-4.1'))))
assert told(requests(1)) == []
builder = call(ws)['agents'][0]['handle']
before = call(ws)

running = notify('running')
time.sleep(8)  # a poll, too
assert has(builder) == {}, 'recorded as delivered before the model saw it'
reply(tool=True)
assert told(requests(2)) == ([running] if passive else [])
if passive:
    until('delivery', lambda: has(builder) == {running: False})
now = call(ws)
assert now['workstream']['brief'] == before['workstream']['brief'] and now['state'] == before['state']
print('Running: ' + ('in the next model step, and delivered only then' if passive else 'untouched without passive sends'))

# The model's last reply is already on its way: this can't extend the turn.
late = notify('late')
time.sleep(8)
reply(tool=False)
until('settled', lambda: call(ws)['workstream']['phase'] == 'failed' and call(ws)['questions'])  # no handoff from the fixture
idle = notify('idle')
resting('IDLE', builder, 2)
assert has(builder) == ({running: False} if passive else {})
print('Last step, then idle: no extra step, no new turn, still owed')

os.kill(int(Path('/tmp/server').read_text()), signal.SIGTERM)
server.wait(timeout=60)
server = serve()
resting('IDLE', builder, 2)
assert [n['id'] for n in call(ws)['notifications']] == [idle, late, running]
call(api + f'agents/{builder}/pause', {})
paused = notify('paused')
resting('PAUSED', builder, 2)
print('Restarted, then paused: kept, and still nobody woken')

# An ordinary turn picks up everything owed, once.
call(api + f'agents/{builder}/send', dict(text='carry on', resume=True))
assert told(requests(3)) == ([running] if passive else [])
time.sleep(8)
call(api + f'notifications/{late}/withdraw', {})
time.sleep(8)
reply(tool=True)
messages = requests(4)
if passive:
    assert sorted(set(told(messages))) == [running, late, idle, paused] and len(told(messages)) == 4, told(messages)
else:
    assert told(messages) == []
# Withdrawn while its message still waited: the same step says so.
assert (f'notification {late} no longer applies' in json.dumps(messages)) == passive
reply(tool=True)
messages = requests(5)
assert json.dumps(messages).count('no longer applies') == (1 if passive else 0)
assert len(told(messages)) == (4 if passive else 0)
reply(tool=False)
resting('IDLE', builder, 5)
print('Resumed: each owed notification once' if passive else 'Resumed: still untouched')

# A replacement starts with what is still active, on any engine.
call(api + f'agents/{builder}/stop', {})
until('stopped', lambda: state(builder) == 'STOPPED')
question = next(q for q in call(ws)['questions'] if not q.get('answer') and not q.get('closedAt'))
call(api + 'questions/' + quote(question['id'], safe='') + '/answer', dict(answer='Retry'))
assert told(requests(6)) == [running, idle, paused]
replacement = until('replacement', lambda: next((a['handle'] for a in call(ws)['agents'] if a['handle'] != builder), None))
until('opening', lambda: has(replacement) == {running: True, idle: True, paused: True})
reply(tool=True)
assert told(requests(7)) == [running, idle, paused], 'told twice'
reply(tool=False)
until('settled', lambda: state(replacement) == 'IDLE')
events = [e['data']['body']['kind'] for e in call(ws)['log'] if e['type'] == 'event']
assert not any('notif' in kind for kind in events), events
assert call(ws)['state']['round'].get('kickbacks', 0) == 0
print('Replaced: its opening task holds the active ones, and they are not sent again')
