"""Only in the isolated tangled-setup probe: an account on Tangled connected in
Settings, then gh's login, and what each is used for, on a real fab serve and
engine, against testdata/forge's Tangled and Git server. The model and a Dagger
Cloud that keeps what it is sent are here."""
import base64
import gzip
import json
import os
import re
import socket
import subprocess
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.error import HTTPError, URLError
from urllib.parse import quote, urlencode
from urllib.request import Request, urlopen


class Fixture(BaseHTTPRequestHandler):
    def respond(self, body, kind='application/json'):
        self.send_response(200)
        self.send_header('Content-Type', kind)
        self.send_header('Content-Length', str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def body(self):
        if self.headers.get('Transfer-Encoding') != 'chunked':
            return self.rfile.read(int(self.headers.get('Content-Length') or 0))
        out = b''
        while size := int(self.rfile.readline().split(b';')[0], 16):
            out += self.rfile.read(size)
            self.rfile.readline()
        self.rfile.readline()
        return out

    def log_message(self, *_):
        pass


# Each workstream's nth model request waits here for its nth reply below.
class Provider(Fixture):
    calls, replies, tools, changed = {}, {}, {}, threading.Condition()

    def do_GET(self):
        with self.changed:
            self.respond(json.dumps(self.tools if self.path == '/tools' else self.calls).encode())

    def do_POST(self):
        data = json.loads(self.body())
        with self.changed:
            if self.path == '/reply':
                self.replies.setdefault(data['ws'], []).append(data)
                self.changed.notify_all()
                return self.respond(b'{}')
            ws = re.search(r'fixture-(\w+)', json.dumps(data['messages']))[1]
            calls = self.calls.setdefault(ws, [])
            n = len(calls)
            calls.append(data['messages'])
            self.tools[ws] = [t['function']['name'] for t in data['tools']]
            self.changed.wait_for(lambda: len(self.replies.get(ws, [])) > n)
            reply = self.replies[ws][n]
        delta, finish = dict(content='Done.'), 'stop'
        if reply['tool']:
            name = next(t['function']['name'] for t in data['tools'] if t['function']['name'].split('_')[-1] == reply['tool'])
            delta['tool_calls'], finish = [dict(index=0, id=f'call_{n}', type='function',
                                                function=dict(name=name, arguments=json.dumps(reply['args'])))], 'tool_calls'
        chunks = [dict(id='fixture', object='chat.completion.chunk', created=1, model=data['model'],
                       choices=[dict(index=0, delta=d, finish_reason=reason)])
                  for d, reason in [(dict(role='assistant', **delta), None), ({}, finish)]]
        self.respond(b''.join(f'data: {json.dumps(c)}\n\n'.encode() for c in chunks) + b'data: [DONE]\n\n', 'text/event-stream')


class Cloud(Fixture):
    """Every trace, log and metric. POST /find counts those with a text in them."""
    sent = []

    def do_GET(self):
        self.respond(b'{}')

    def do_POST(self):
        body = self.body()
        if self.path == '/find':
            return self.respond(json.dumps(sum(contains(b, body) for b in self.sent)).encode())
        self.sent.append(gzip.decompress(body) if self.headers.get('Content-Encoding') == 'gzip' else body)
        self.respond(b'', 'application/x-protobuf')


def contains(data, text):
    """As it is, or in base64, which starts at any of three offsets."""
    encoded = [base64.b64encode(b'\0' * n + text)[n and n + 1:].rstrip(b'=')[:-1] for n in range(3)]
    return any(form in data for form in [text, *encoded])


if sys.argv[1:] == ['provider']:
    threading.Thread(target=ThreadingHTTPServer(('', 8005), Cloud).serve_forever, daemon=True).start()
    ThreadingHTTPServer(('', 8080), Provider).serve_forever()

home = Path(os.environ['FAB_HOME'])
assert str(home) == '/tmp/tangled-setup' and not home.exists()
address = socket.gethostbyname('provider')
api, tangled, provider = 'http://127.0.0.1:7070/v1/', 'http://provider:8001/', 'http://provider:8080/'
first, second, third = 'first-app-password', 'second-app-password', 'third-app-password'
said = []  # what fab answered, all of it, to look for them in

# This checkout's Tangled is the fixture, by its address: the engine's own
# containers don't know its name. Its helper is already compiled. Nothing else
# about it changes.
hosts, adapter = Path('forge/hosts.dang'), Path('forge/tangled.dang')
servers = ''.join(f'.withEnvVariable("TANGLED_{name}", "http://{address}:{port}")' for name, port in [('API', 8001), ('KNOT', 8002), ('PDS', 8003)])
for path, old, new in [(hosts, 'keys.tangledRepo, client)', f'keys.tangledRepo, client ?? tools{servers})'),
                       (adapter, '"https://tangled.org/" + id[1]!', f'"http://{address}/" + id[1]!'),
                       (adapter, '"https://" + repo }', f'"http://{address}/" + repo }}'),
                       (adapter, 'fab-tangled", tangledHelper)', 'fab-tangled", currentModule.source.file("fab-tangled"))')]:
    text = path.read_text()
    assert text.count(old) == 1, (path, old)
    path.write_text(text.replace(old, new))


def call(url, body=None, raw=False):
    try:
        data = body if raw else json.dumps(body).encode() if body is not None else None
        with urlopen(Request(url, data, {'Content-Type': 'application/json'}), timeout=120) as r:
            answer = r.read()
            if url.startswith(api):
                said.append(answer)
            return json.loads(answer)
    except HTTPError as e:
        said.append(answer := e.read())
        raise AssertionError((url, e.code, answer)) from e


def ws(name):
    return call(api + 'workstreams/' + name)


def until(what, test, seconds=900):
    for _ in range(seconds):
        if got := test():
            return got
        time.sleep(1)
    raise AssertionError((what, [(d['id'], d['phase'], d.get('error')) for d in call(api + 'workstreams')['workstreams']],
                          {k: len(v) for k, v in call(provider).items()}, Path('/tmp/serve.log').read_text()[-4000:]))


def start(name, repo, **more):
    call(api + 'workstreams', dict(path=name, title=name, brief=f'fixture-{name}', repo=repo, base='main',
                                   models=dict(build=dict(model='gpt-4.1'), gate=dict(model='gpt-4.1')), **more))


def question(name):
    asked = [q for q in ws(name)['questions'] if not q.get('answer') and not q.get('closedAt')]
    return asked[0] if asked else None


def stopped(name, *says, before=None):
    """It failed for this reason, with no builder and nothing asked of a model."""
    asked = until(f'{name} to stop', lambda: (q := question(name)) and q['id'] != before and q)
    d = ws(name)
    error = d['state']['failure']['error']
    assert d['workstream']['phase'] == 'failed' and all(s in error for s in says), error
    assert not d['agents'] and name not in call(provider), d['agents']
    print(f'{name}: {error}')
    return asked['id']


def retry(name):
    asked = question(name)['id']
    call(api + 'questions/' + quote(asked, safe='') + '/answer', dict(answer='Retry'))
    return asked


def building(name):
    """Its builder runs, and has asked the model once."""
    until(f"{name}'s builder", lambda: len(call(provider).get(name, [])) == 1 and ws(name)['workstream']['phase'] == 'build')
    assert [a['role'] for a in ws(name)['agents']] == ['builder'] and not question(name)


def holder(name):
    return json.loads((home / f'sessions/{name}.json').read_text())['pid']


def connect(password, handle='alice.test', refused=None):
    try:
        got = call(api + 'settings/tangled', dict(handle=handle, password=password))
        assert not refused and got['tangled'] == dict(handle='alice.test', connected=True), got
    except AssertionError as e:
        if not refused or refused not in str(e):
            raise


def account(**has):
    call(tangled + 'set?' + urlencode(has))


subprocess.Popen(['dagger', 'api', 'with-session', 'fab', 'serve', '--tick', '0', '--tick-deliver', '0', '--listen', '127.0.0.1:7070'],
                 stdout=open('/tmp/serve.log', 'a'), stderr=subprocess.STDOUT)
for _ in range(120):
    try:
        call(api + 'workstreams')
        break
    except URLError:
        time.sleep(1)

# A pull request of someone's, to review.
heads = {ref: sha for sha, ref in (line.split() for line in subprocess.check_output(['git', 'ls-remote', 'http://provider/any'], text=True).splitlines())}
main, topic = heads['refs/heads/main'], heads['refs/heads/topic']
repo, fork = 'did:plc:repoooooooooooooooooooo', 'did:plc:forkkkkkkkkkkkkkkkkkkkk'
account(password=first, topic=topic)
knot = 'http://provider:8002/xrpc/'
call(knot + 'com.atproto.repo.createRecord', dict(repo=repo, record=dict(title=dict(text='Topic'), body=dict(text='Prose'), state='open', targetBranch='main', createdAt='2026-01-01T00:00:00Z')))
call(knot + 'org.tangled.review.submitPatch', dict(repo=repo, patch=dict(ticket='1', base=dict(oid=main), head=dict(oid=topic), sourceRepo=fork, sourceBranch='topic')))

core = 'https://tangled.org/team.test/core'
start('core', core)
start('review', core, prs=[core + '/pulls/1'], stages=['gate'])
start('github', 'vito/fab')
stopped('core', 'Connect your Tangled account in Settings, then Retry.')
until('the review', lambda: call(provider).get('review'))
assert ws('review')['workstream']['phase'] == 'gate' and {a['role'] for a in ws('review')['agents']} == {'gate'}, ws('review')
building('github')
print('No account: no builder, while a review and GitHub go ahead')
session = holder('core')

# From here on the open session sees whatever Settings has.
connect('wrong-app-password', refused='refused this app password')
assert call(api + 'settings')['tangled'] == dict(handle='', connected=False)
connect(first, ' @Alice.Test ')
file = home / 'tangled/alice.test.password'
file.rename('/tmp/aside')
stopped('core', "can't read alice.test's app password. Connect again in Settings, then Retry.", before=retry('core'))
connect(first)
account(password=second)
stopped('core', "Tangled refused alice.test's app password. Connect again in Settings, then Retry.", before=retry('core'))
connect(second)
retry('core')
building('core')
assert holder('core') == session
print('Connected in Settings: Retry starts the builder in the same session')

start('bare', 'https://tangled.org/team.test/bare')
start('twice', 'https://tangled.org/team.test/twice')
start('own', 'https://tangled.org/alice.test/own')
stopped('bare', 'has no fork of tangled.org/team.test/bare', 'then Retry')
stopped('twice', 'more than one fork', 'keep one, then Retry')
building('own')
print('One fork, or a repository of his own, and no other')

# And so does a builder already at work, when it comes to push.
account(password=third)
connect(third)
call(provider + 'reply', dict(ws='core', tool='push', args=dict(branch='fab/core/topic')))


def pushed():
    # No default rule covers a push to Tangled, so the owner is asked, by name.
    for p in call(api + 'prompts')['prompts']:
        print('Asked:', p.get('kind'), p.get('approval', {}).get('subject'))
        assert p['ws'] == 'core' and p['type'] == 'approval', p
        assert p['approval']['subject'] == f'http://{address}:8002/alice.test/core-fork', p
        call(api + f"prompts/core/{p['id']}", dict(approval='once'))
    return len(call(provider)['core']) == 2


try:
    until('the push', pushed, 180)
except AssertionError:
    print(json.dumps(call(tangled + 'log')[-12:]), (home / 'sessions/core.log').read_text()[-6000:])
    raise
result = json.dumps(call(provider)['core'][1][-1])
log = call(tangled + 'log')
logins = [json.loads(r['sent'])['password'] for r in log if r['method'] == 'com.atproto.server.createSession']
assert logins[-1] == third and first not in logins[logins.index(second):] and second not in logins[logins.index(third):], logins
assert subprocess.check_output(['git', 'ls-remote', 'http://provider/any', 'refs/heads/fab/core/topic']), result
assert any(r['sent'] == '/alice.test/core-fork/git-receive-pack' and r['auth'] for r in log) and holder('core') == session
print('Replaced under a running builder: it pushes with the new one:', result[:300])


# All of that was without gh. Once it is signed in, GitHub work and chiefs have
# its token, in an open session too, with no setting for it.
def chief(name):
    call(api + 'conversations', dict(text=f'fixture-{name}', model='gpt-4.1'))
    until(f'the chief {name}', lambda: call(provider).get(name), 180)
    call(provider + 'reply', dict(ws=name, tool=None))
    return any(t.split('_')[-1] == 'gh' for t in call(provider + 'tools')[name])


def github():
    return re.search(r'"builderGithub": "((?:[^"\\]|\\.)*)', json.dumps(call(api + 'workstreams/github/preflight')))[1]


token = 'ghp_' + '0' * 36
assert not call(api + 'settings/github')['login'] and "GitHub isn't signed in" in github() and not chief('signedout')
gh = Path('/usr/local/bin/gh')
gh.write_text(f'#!/bin/sh\ncase "$*" in "auth token --hostname github.com") echo {token};; *) echo alice;; esac\n')
gh.chmod(0o755)
assert call(api + 'settings/github') == dict(login='alice')
# GitHub itself answers this one, about a token it never gave.
assert 'Bad credentials' in github() and chief('signedin'), github()
print('Signed in with gh: GitHub work and a chief have its token:', github())

# The passwords went to the account server, and into one file.
time.sleep(10)  # telemetry is sent in batches
passwords = ['wrong-app-password', first, second, third, token]
found = {text: call('http://provider:8005/find', text.encode(), raw=True) for text in ['alice.test.password', 'checkPush', *passwords]}
assert found['alice.test.password'] and found['checkPush'] and not any(found[p] for p in passwords), found
for path in ['workstreams', 'activity', 'settings', 'sessions', 'agents', *(f'workstreams/{name}{more}' for name in ['core', 'own'] for more in ['', '/events', '/provenance', '/preflight'])]:
    call(api + path)
assert len(said) > 50 and not [s for s in said for password in passwords if contains(s, password.encode())]
kept = [p for p in [Path('/tmp/serve.log'), *home.rglob('*')] if p.is_file()]
assert any(p.name == 'core.log' for p in kept) and any(p.name == 'fab.db' for p in kept), kept
assert [(p, password) for p in kept for password in passwords if contains(p.read_bytes(), password.encode())] == [(file, third)]
assert file.stat().st_mode & 0o777 == 0o600 and file.parent.stat().st_mode & 0o777 == 0o700
print(f'In one of {len(kept)} files of fab’s, in none of {len(said)} answers, nor in what Dagger Cloud was sent:', found)
