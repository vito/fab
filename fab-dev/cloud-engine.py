"""Only in the isolated cloud-engine probe: a workstream on each of two engines.

The second engine stands in for Dagger Cloud's, behind a proxy that can cut it
off. The launcher configured as [cloud_engine] cli runs the real pinned CLI and
only replaces --engine=cloud. Both engines call the fake provider here.
"""
import base64
import json
import os
import re
import signal
import socket
import subprocess
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.error import HTTPError, URLError
from urllib.parse import quote
from urllib.request import Request, urlopen


# Each workstream's nth model request waits here for its nth reply below. A
# request says which engine it came from.
class Provider(BaseHTTPRequestHandler):
    calls, replies, changed = dict(here=[], there=[]), dict(here=[], there=[]), threading.Condition()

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
                self.replies[data['ws']].append(data)
                self.changed.notify_all()
                return self.respond(b'{}')
            ws = 'there' if 'fixture-there' in json.dumps(data['messages']) else 'here'
            n = len(self.calls[ws])
            self.calls[ws].append(dict(engine=self.client_address[0], messages=data['messages']))
            assert self.changed.wait_for(lambda: len(self.replies[ws]) > n, 600)
            reply = self.replies[ws][n]
        delta, finish = dict(content=f'{ws} reply {n}'), 'stop'
        if reply['tool']:
            name = next(t['function']['name'] for t in data['tools'] if t['function']['name'].split('_')[-1] == reply['tool'])
            delta['tool_calls'], finish = [dict(index=0, id=f'call_{n}', type='function',
                                                function=dict(name=name, arguments=json.dumps(reply['args'])))], 'tool_calls'
        chunks = [dict(id='fixture', object='chat.completion.chunk', created=1, model=data['model'],
                       choices=[dict(index=0, delta=d, finish_reason=reason)])
                  for d, reason in [(dict(role='assistant', **delta), None), ({}, finish)]]
        self.respond(b''.join(f'data: {json.dumps(c)}\n\n'.encode() for c in chunks) + b'data: [DONE]\n\n', 'text/event-stream')


if sys.argv[1:] == ['provider']:
    ThreadingHTTPServer(('', 8080), Provider).serve_forever()


class Link:
    """The network between the pinned CLI and its engine."""
    up, open = True, []

    def __init__(self):
        server = socket.create_server(('127.0.0.1', 12340))
        threading.Thread(target=self.accept, args=[server], daemon=True).start()

    def accept(self, server):
        while True:
            near = server.accept()[0]
            if not self.up:
                near.close()
                continue
            far = socket.create_connection(('cloud-engine', 1234))
            self.open += [near, far]
            for a, b in [(near, far), (far, near)]:
                threading.Thread(target=self.copy, args=[a, b], daemon=True).start()

    def copy(self, a, b):
        try:
            while data := a.recv(1 << 16):
                b.sendall(data)
        except OSError:
            pass
        for s in (a, b):
            try:
                s.shutdown(socket.SHUT_RDWR)
            except OSError:
                pass

    def cut(self):
        self.up = False
        for s in self.open:
            try:
                s.shutdown(socket.SHUT_RDWR)
            except OSError:
                pass
        self.open = []


home = Path('/tmp/cloud-engine')
assert os.environ['FAB_HOME'] == str(home) and not home.exists()
api = 'http://127.0.0.1:7070/v1/'
provider = 'http://provider:8080/'
launches = Path('/tmp/launches')
launches.write_text('')
home.mkdir()
(home / 'fab.toml').write_text('[cloud_engine]\nversion = "v1.0.1"\ncli = "/usr/local/bin/cloud-dagger"\n')
link = Link()


def call(url, body=None, raw=False):
    try:
        data = json.dumps(body).encode() if body is not None else None
        with urlopen(Request(url, data, {'Content-Type': 'application/json'}), timeout=65) as r:
            return r.read() if raw else json.load(r)
    except HTTPError as e:
        raise AssertionError((e.code, e.read())) from e


def ws(name):
    return call(api + 'workstreams/' + name)


def serve():
    # Leave the control session's address behind, to look agents up in it.
    proc = subprocess.Popen(['dagger', 'api', 'with-session', 'sh', '-c',
                             'echo "$DAGGER_SESSION_PORT $DAGGER_SESSION_TOKEN" >/tmp/control; echo $$ >/tmp/server; '
                             'exec fab serve --tick 0 --tick-deliver 0 --listen 127.0.0.1:7070'],
                            stdout=open('/tmp/serve.log', 'a'), stderr=subprocess.STDOUT)
    for _ in range(90):
        try:
            call(api + 'workstreams')
            return proc
        except URLError:
            time.sleep(1)
    raise AssertionError('no server: ' + Path('/tmp/serve.log').read_text()[-3000:])


def until(what, test):
    for _ in range(180):
        if got := test():
            return got
        time.sleep(1)
    d = ws('there')
    raise AssertionError((what, d['workstream'], d['session'], d['engineUnavailable'], d['agents'], d['questions'],
                          {k: len(v) for k, v in call(provider).items()}, launches.read_text(),
                          Path('/tmp/serve.log').read_text()[-4000:]))


def request(name, n):
    """The nth model request of a workstream, once made. None beyond it may exist."""
    calls = until(f'request {n} of {name}', lambda: len(c := call(provider)[name]) >= n and c)
    assert len(calls) == n, len(calls)
    return calls[-1]


def reply(name, tool=None, **args):
    call(provider + 'reply', dict(ws=name, tool=tool, args=args))


def last(req):
    return json.dumps(req['messages'][-1])


def gql(port, token, query, **variables):
    auth = base64.b64encode(f'{token}:'.encode()).decode()
    req = Request(f'http://127.0.0.1:{port}/query', json.dumps(dict(query=query, variables=variables)).encode(),
                  {'Content-Type': 'application/json', 'Authorization': 'Basic ' + auth})
    with urlopen(req, timeout=65) as r:
        return json.load(r)


def holder(name):
    return json.loads((home / f'sessions/{name}.json').read_text())


def opened():
    """How often fab had the pinned CLI open a session."""
    return sum(' session ' in line for line in launches.read_text().splitlines())


def notified(name):
    return [(n['text'], d['handle']) for n in ws(name)['notifications'] for d in n['deliveries']]


def stop_serve():
    os.kill(int(Path('/tmp/server').read_text()), signal.SIGTERM)
    server.wait(timeout=60)


def alive(pid):
    try:
        return Path(f'/proc/{pid}/stat').read_text().rsplit(')', 1)[1].split()[0] != 'Z'
    except FileNotFoundError:
        return False


server = serve()
assert call(api + 'settings')['cloudEngine'] == {'version': 'v1.0.1'}
for name, engine in [('here', 'default'), ('there', 'cloud')]:
    call(api + 'workstreams', dict(path=name, title=name, brief=f'fixture-{name}', repo='vito/fab', engine=engine,
                                   models=dict(build=dict(model='gpt-4.1'))))
local, cloud = request('here', 1)['engine'], request('there', 1)['engine']
assert local != cloud
here, there = (ws(name)['agents'][0]['handle'] for name in ['here', 'there'])
assert here != there
assert ws('here')['sessions'][0].get('engine') is None
seen = ws('there')['sessions'][0]['engine']
assert seen['pin'] == 'v1.0.1' and seen['version'].startswith('v1.0.1'), seen
print(f'Both at work: {here} on the local engine, {there} on the other, {seen}')

# Handles stop at the engine: fab's own session can't find the Cloud agent.
control = Path('/tmp/control').read_text().split()
state = 'query($h: String!) { agent(handle: $h) { state } }'
assert gql(*control, state, h=here)['data']['agent']['state'] == 'RUNNING'
missing = gql(*control, state, h=there)
assert missing.get('errors'), missing
info = holder('there')
assert gql(info['port'], info['session_token'], state, h=there)['data']['agent']['state'] == 'RUNNING'
for handle in [here, there]:
    assert call(api + f'agents/{handle}')['live']['state'] == 'RUNNING'
print("fab's session can't see the Cloud agent; fab reads both")

# A notification and its receipt, mid-turn. v1.0.0 has no passive sends.
call(api + 'notifications', dict(workstreams=['here', 'there'], text='notice-fixture'))
time.sleep(8)  # a poll
for name in ['here', 'there']:
    reply(name, 'write', filePath='probe.txt', contents=name)
assert 'notice-fixture' not in json.dumps(request('here', 2)['messages'])
assert 'notice-fixture' in json.dumps(request('there', 2)['messages'])
until('the receipt', lambda: notified('there') == [('notice-fixture', there)])
assert notified('here') == []
print('Notified: in the Cloud agent’s next step, with its receipt')

# A private RESULT file, from the engine to fab and back.
reply('there', 'DangEval', source='notes.writeNote(ws: ws, id: "measured", kind: NotesKind.RESULT, text: "Measured", '
      'files: [directory.withNewFile("out.txt", "made-remotely").file("out.txt")])')
answer = last(request('there', 3))
assert 'noted' in answer, answer
note = call(api + 'notes/there%2Fmeasured')['note']
assert call(api + f'note-files/{note["citation"]}/1', raw=True) == b'made-remotely'
reply('there', 'DangEval', source=f'notes.noteFile(citation: "{note["citation"]}", index: 1).contents')
assert 'made-remotely' in last(request('there', 4))
print('RESULT file written and read back through the tunnel')

# A prompt in the Cloud session's queue is the owner's to answer.
asked = {}
info = holder('there')
asking = threading.Thread(target=lambda: asked.update(gql(info['port'], info['session_token'],
                                                          '{ prompt(message: "Go on?") { boolean(default: false) } }')))
asking.start()
prompt = until('the prompt', lambda: next((p for p in call(api + 'prompts')['prompts'] if p['message'] == 'Go on?'), None))
assert prompt['ws'] == 'there', prompt
call(api + 'prompts/there/' + quote(prompt['id'], safe=''), dict(boolean=True))
asking.join(60)
assert asked['data']['prompt']['boolean'] is True, asked
print('Prompt answered')

# It asks, and waits idle with its engine. Pausing it and sending to it work.
reply('there', 'writeNote', id='pick', kind='QUESTION', text='Which?', blocking=True, options=['alpha', 'beta'], recommended='alpha')
request('there', 5)
reply('there')
until('waiting', lambda: ws('there')['workstream'].get('waitingOn') and ws('there')['agents'][0]['state'] == 'IDLE')
call(api + f'agents/{there}/pause', {})
assert call(api + f'agents/{there}')['live']['state'] == 'PAUSED'

# fab restarts meanwhile, and finds both sessions again.
pids = {name: holder(name)['pid'] for name in ['here', 'there']}
stop_serve()
server = serve()
assert {name: holder(name)['pid'] for name in pids} == pids and opened() == 1
for name in pids:
    assert ws(name)['session'] == 'held'
sent = call(api + f'agents/{there}/send', dict(text='carry-on-fixture', resume=True))
assert not sent.get('resumeError'), sent
assert 'carry-on-fixture' in json.dumps(request('there', 6)['messages'])
reply('there')
until('idle again', lambda: ws('there')['agents'][0]['state'] == 'IDLE')
call(api + 'notes/there%2Fpick/answer', dict(answer='alpha-fixture'))
assert 'alpha-fixture' in json.dumps(request('there', 7)['messages'])
reply('there', 'writeNote', id='after', kind='RESULT', text='Written after the restart')
request('there', 8)
assert call(api + 'notes/there%2Fafter')['note']['text'] == 'Written after the restart'
messages = call(api + f'agents/{there}')['messages']
assert any('carry-on-fixture' in json.dumps(m) for m in messages)
print('fab restarted: same sessions, no second engine; sent to, answered, and its notes still arrive')

# The connection is cut mid-turn. Its agent is gone, and nothing replaces the engine.
link.cut()
why = until('the loss', lambda: ws('there')['engineUnavailable'])
print('Cut off:', why)
lost = ws('there')
assert lost['agents'][0]['state'] == 'LOST' and lost['workstream']['error'], lost['agents']
link.up = True
for _ in range(3):
    call(api + 'workstreams/there/tick', {})
    time.sleep(3)
    got = call(api + f'agents/{there}')
    # As it was when it last settled for fab, like a local one's.
    assert got['live'].get('error') and got.get('storedAt') and 'made-remotely' in json.dumps(got['messages']), got['live']
assert opened() == 1 and ws('there')['engineUnavailable'], launches.read_text()
assert not alive(info['pid']), 'the cut-off holder lives on'
assert ws('here')['agents'][0]['state'] == 'RUNNING' and len(call(provider)['here']) == 2
print('Its history is kept, no engine was opened for it, and the local agent never noticed')

# The owner opens another, and a new builder takes over there.
call(api + 'workstreams/there/engine', {})
request('there', 9)
assert opened() == 2 and ws('there')['engineUnavailable'] == ''

# That engine's holder dies, too.
os.killpg(holder('there')['pid'], signal.SIGKILL)
until('the second loss', lambda: ws('there')['engineUnavailable'])
call(api + 'workstreams/there/tick', {})
time.sleep(5)
assert opened() == 2 and len(call(provider)['there']) == 9
call(api + 'workstreams/there/engine', {})
opening = request('there', 10)
assert opened() == 3 and opening['engine'] == cloud
agents = until('the new builder to run', lambda: (a := ws('there')['agents'])[-1]['state'] == 'RUNNING' and a)
assert [a['state'] for a in agents] == ['LOST', 'LOST', 'RUNNING'], agents
print('Holder killed: opened again only when asked, with one new builder')

# Finished without a PR, from there, it gives the engine back.
assignment = re.findall(r'finishWithResults\(assignment: \\"([^"\\]+)', json.dumps(opening['messages']))[-1]
for _ in range(2):
    reply('there')  # to the turns that ended with their engines
reply('there', 'finishWithResults', assignment=assignment, html='<!doctype html><h1>Measured remotely</h1>', description='Measured.', evidence=[note['citation']])
answer = last(request('there', 11))
assert 'Finish submitted' in answer, (assignment, answer)
reply('there')
until('done', lambda: ws('there')['workstream']['phase'] == 'done')
pid = holder('there')['pid'] if (home / 'sessions/there.json').exists() else None
done = until('released', lambda: (d := ws('there'))['session'] == 'released' and all(s.get('endedAt') for s in d['sessions']) and d)
assert pid is None or not alive(pid)
assert done['engineUnavailable'] == '' and done['reports'], done['reports']
page = call('http://127.0.0.1:7070' + done['reports'][-1]['url'], raw=True).decode()
assert 'Measured remotely' in page, page[:500]
call(api + 'workstreams/there/tick', {})
time.sleep(5)
until('released again', lambda: ws('there')['session'] == 'released')
assert opened() == 3
print('finishWithResults: done, reported and released; reading and ticking it opens nothing')

assert {c['engine'] for c in call(provider)['here']} == {local} and {c['engine'] for c in call(provider)['there']} == {cloud}
assert ws('here')['agents'][0]['state'] == 'RUNNING' and holder('here')['pid'] == pids['here']
lines = launches.read_text().splitlines()
assert all(line.startswith('--x-release=v1.0.1 ') and line.endswith(' leave=1 engine= release=') for line in lines), lines
print('Every model request came from its workstream’s own engine')
