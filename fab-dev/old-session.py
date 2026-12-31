"""Only in the isolated old-session probe: a new `fab serve` finishes what the
old one's sessions began.

/old is the last fab whose factory reports state version 2, run by its own
binary. Its factory, agents and tools are real. This file stands in for the
model and for GitHub: Git over HTTP, and the few `gh` calls that deliver a PR.
"""
import json
import os
import re
import signal
import socket
import sqlite3
import subprocess
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.error import HTTPError, URLError
from urllib.parse import quote
from urllib.request import Request, urlopen

REPO = 'vito/fixture'


def git(*args):
    return subprocess.run(['git', '--git-dir=/repos/fixture.git', *args], capture_output=True, text=True, check=True).stdout.strip()


# A builder's nth model request waits for its nth reply below, so it is at work
# for as long as that takes. Reviewers and reporters answer at once.
class Fixture(BaseHTTPRequestHandler):
    calls, replies, changed = {}, {}, threading.Condition()
    pulls, writes = [], []

    def respond(self, body, kind='application/json', status=200, headers=()):
        self.send_response(status)
        for k, v in headers or [('Content-Type', kind)]:
            self.send_header(k, v)
        self.end_headers()
        self.wfile.write(body)

    def body(self):
        if self.headers.get('Transfer-Encoding', '') != 'chunked':
            return self.rfile.read(int(self.headers.get('Content-Length') or 0))
        out = b''
        while size := int(self.rfile.readline().split(b';')[0], 16):
            out += self.rfile.read(size)
            self.rfile.readline()
        self.rfile.readline()
        return out

    def do_GET(self):
        if self.path.startswith('/git/'):
            return self.git()
        self.respond(json.dumps(dict(calls=self.calls, pulls=self.pulls, writes=self.writes)).encode())

    def do_POST(self):
        if self.path.startswith('/git/'):
            return self.git()
        data = json.loads(self.body())
        if self.path == '/reply':
            with self.changed:
                self.replies.setdefault(data['ws'], []).append(data)
                self.changed.notify_all()
            return self.respond(b'{}')
        if self.path == '/gh':
            try:
                return self.respond(json.dumps(self.gh(data['args'], data['body'])).encode())
            except Exception as e:
                return self.respond(repr((e, data['args'])).encode(), status=400)
        self.model(data)

    def git(self):
        path, _, query = self.path.partition('?')
        body = self.body()
        env = dict(PATH=os.environ['PATH'], GIT_PROJECT_ROOT='/repos', GIT_HTTP_EXPORT_ALL='1',
                   PATH_INFO='/fixture.git' + re.sub(rf'^/git/{REPO}(\.git)?', '', path), QUERY_STRING=query,
                   REQUEST_METHOD=self.command, CONTENT_TYPE=self.headers.get('Content-Type', ''),
                   CONTENT_LENGTH=str(len(body)), HTTP_CONTENT_ENCODING=self.headers.get('Content-Encoding', ''),
                   GIT_PROTOCOL=self.headers.get('Git-Protocol', ''))
        out = subprocess.run(['git', 'http-backend'], input=body, env=env, capture_output=True, check=True).stdout
        head, _, rest = out.partition(b'\r\n\r\n')
        headers = [line.split(': ', 1) for line in head.decode().split('\r\n')]
        status = next((int(v.split()[0]) for k, v in headers if k == 'Status'), 200)
        self.respond(rest, status=status, headers=[h for h in headers if h[0] != 'Status'])

    def pull(self, n):
        p = self.pulls[int(n) - 1]
        repo = dict(full_name=REPO, default_branch='main')
        return dict(number=p['number'], html_url=f'https://github.com/{REPO}/pull/{p["number"]}', state='open', merged=False,
                    draft=p['draft'], title=p['title'], body=p['body'], user=dict(login='owner'),
                    head=dict(ref=p['branch'], sha=git('rev-parse', p['branch']), repo=repo),
                    base=dict(ref=p['base'], sha=git('rev-parse', p['base']), repo=repo))

    def gh(self, args, body):
        flag = lambda name: args[args.index(name) + 1]
        if args[0] == 'api':
            path = next(a for a in args[1:] if a == 'user' or a.startswith('repos/'))
            if path == 'user':
                return dict(login='owner')
            assert path.startswith(f'repos/{REPO}/')
            path = path.removeprefix(f'repos/{REPO}/')
            if m := re.fullmatch(r'pulls/(\d+)', path):
                return self.pull(m[1])
            if m := re.fullmatch(r'git/matching-refs/heads/(.+)', path):
                lines = git('for-each-ref', '--format=%(refname) %(objectname)', 'refs/heads/' + m[1] + '*').splitlines()
                return [dict(ref=ref, object=dict(sha=sha)) for ref, sha in (line.split() for line in lines)]
            if path == 'pulls':
                return [self.pull(p['number']) for p in self.pulls]
        assert args[0] == 'pr' and flag('--repo') == REPO
        self.writes.append(args[1])
        if args[1] == 'create':
            assert '--draft' in args
            self.pulls.append(dict(number=len(self.pulls) + 1, branch=flag('--head'), base=flag('--base'), title=flag('--title'), body=body, draft=True))
        elif args[1] == 'edit':
            assert args[3:] == ['--repo', REPO, '--body-file', '/body']
            self.pulls[int(args[2]) - 1]['body'] = body
        elif args[1] == 'ready':
            self.pulls[int(args[2]) - 1]['draft'] = False
        else:
            raise ValueError('unexpected write')
        return {}

    def model(self, data):
        tools = {t['function']['name'].split('_')[-1]: t['function']['name'] for t in data['tools']}
        text = json.dumps(data['messages'])
        name, args = None, {}
        if 'completeReview' in tools or 'submitReport' in tools:
            if data['messages'][-1]['role'] != 'tool':
                name, args = ('completeReview', dict(expectedFindings=0)) if 'completeReview' in tools else (
                    'submitReport', dict(html='<!doctype html><h1>Delivered by the old session</h1>', description='Delivered.', evidence=['PR #1']))
        else:
            ws = re.search('fixture-(pr|result|held)', text)[1]
            with self.changed:
                calls = self.calls.setdefault(ws, [])
                n = len(calls)
                calls.append(data['messages'])
                assert self.changed.wait_for(lambda: len(self.replies.get(ws, [])) > n, 1200)
                name, args = self.replies[ws][n]['tool'], self.replies[ws][n]['args']
        delta, finish = dict(content='done'), 'stop'
        if name:
            delta['tool_calls'], finish = [dict(index=0, id=f'call_{time.time_ns()}', type='function',
                                                function=dict(name=tools[name], arguments=json.dumps(args)))], 'tool_calls'
        chunks = [dict(id='fixture', object='chat.completion.chunk', created=1, model=data['model'],
                       choices=[dict(index=0, delta=d, finish_reason=reason)])
                  for d, reason in [(dict(role='assistant', **delta), None), ({}, finish)]]
        self.respond(b''.join(f'data: {json.dumps(c)}\n\n'.encode() for c in chunks) + b'data: [DONE]\n\n', 'text/event-stream')


if sys.argv[1:] == ['provider']:
    subprocess.run('''set -e
        git init -q -b main /seed && cd /seed && echo fixture >README.md && git add .
        git -c user.name=dev -c user.email=dev@example.org commit -qm 'readme: a fixture'
        git clone -q --bare /seed /repos/fixture.git
        git --git-dir=/repos/fixture.git config http.receivepack true
        git --git-dir=/repos/fixture.git config uploadpack.allowAnySHA1InWant true''', shell=True, check=True)
    ThreadingHTTPServer(('', 8080), Fixture).serve_forever()

home = Path('/tmp/old-session')
assert os.environ['FAB_HOME'] == str(home) and not home.exists()
api = 'http://127.0.0.1:7070/v1/'
fixture = 'http://provider:8080/'
# By its address: what the engine runs doesn't know the name.
github = f'http://{socket.gethostbyname("provider")}:8080'


def patch(file, old, new):
    source = Path('/old', file).read_text()
    assert source.count(old) == 1, (file, old)
    Path('/old', file).write_text(source.replace(old, new))


# Only where GitHub is, and which gh reads it.
patch('factory/rules.dang', '"https://github.com/" + repoSlug(repo)', f'"{github}/git/" + repoSlug(repo)')
patch('delivery/main.dang', 'git("https://github.com/" + p.headRepo', f'git("{github}/git/" + p.headRepo')
patch('delivery/github.dang', 'ls-remote "https://github.com/$HR.git"', f'ls-remote "{github}/git/$HR.git"')
patch('factory/main.dang', '''.withEnvVariable("GH_VERSION", ghVersion)
    .withExec(["sh", "-ec", installGhScript])''', """.withExec(["apk", "add", "--no-cache", "curl"])
    .withNewFile("/usr/local/bin/gh", '''
      #!/bin/sh
      set -eu
      filter= body=/dev/null prev=
      for a; do
        case "$prev" in --jq) filter=$a ;; --body-file) body=$a ;; esac
        prev=$a
      done
      jq -n --rawfile body "$body" '{args: $ARGS.positional, body: $body}' --args -- "$@" |
        curl -sS --fail-with-body --data-binary @- FIXTURE/gh >/tmp/said || { cat /tmp/said >&2; exit 1; }
      if [ -n "$filter" ]; then jq -r "$filter" /tmp/said; else cat /tmp/said; fi
    ''', permissions: 493)""".replace('FIXTURE', github))
with open('/old/dagger.toml', 'a') as f:
    f.write('\n[modules.factory.settings]\ngithubToken = "cmd://printf not-a-token"\n')
subprocess.run('git init -q && git add -A && git -c user.name=dev -c user.email=dev@example.org commit -qm fixtures', shell=True, check=True, cwd='/old')


def call(url, body=None, raw=False):
    try:
        data = json.dumps(body).encode() if body is not None else None
        with urlopen(Request(url, data, {'Content-Type': 'application/json'}), timeout=65) as r:
            return r.read() if raw else json.load(r)
    except HTTPError as e:
        raise AssertionError((url, e.code, e.read())) from e


def ws(name):
    return call(api + 'workstreams/' + name)


def serve(binary, workspace):
    proc = subprocess.Popen(['dagger', 'api', 'with-session', 'sh', '-c',
                             f'echo $$ >/tmp/server; exec {binary} serve --workspace {workspace} --tick 0 --tick-deliver 0 --listen 127.0.0.1:7070'],
                            cwd=workspace, stdout=open('/tmp/serve.log', 'a'), stderr=subprocess.STDOUT)
    for _ in range(180):
        try:
            call(api + 'workstreams')
            return proc
        except URLError:
            time.sleep(1)
    raise AssertionError('no server: ' + Path('/tmp/serve.log').read_text()[-3000:])


def holder(name):
    file = home / f'sessions/{name}.json'
    return json.loads(file.read_text())['pid'] if file.exists() else None


pids = {}


def until(what, test):
    for _ in range(600):
        for name, pid in pids.items():
            assert holder(name) in (pid, None), f'{name} got another session'
        if got := test():
            return got
        time.sleep(1)
    seen = {n: (d['workstream']['phase'], d['workstream'].get('error'), d['session'], d['questions'], d['agents']) for n in pids or ['pr'] for d in [ws(n)]}
    raise AssertionError((what, seen, {n: pending(n) for n in seen}, call(fixture)['writes'], call(api + 'prompts')['prompts'], Path('/tmp/serve.log').read_text()[-5000:]))


def request(name, n):
    """A builder's nth model request, once made. None beyond it may exist."""
    calls = until(f'request {n} of {name}', lambda: len(c := call(fixture)['calls'].get(name, [])) >= n and c)
    assert len(calls) == n, len(calls)
    return calls[-1]


def reply(name, tool=None, **args):
    call(fixture + 'reply', dict(ws=name, tool=tool, args=args))


def steered(name, n, text):
    """Has a builder take model steps after its nth until a steer is in one. A
    steer is sent between two, and its own step in fab ends only then."""
    for _ in range(300):
        time.sleep(1)
        reply(name, 'write', filePath='step.txt', contents=f'{n}\n')
        n += 1
        if text in json.dumps(request(name, n)):
            return n
    raise AssertionError((text, pending(name), ws(name)['workstream']))


def last(messages):
    return json.dumps(messages[-1])


def assignment(messages):
    """The assignment ID in the builder's latest instructions."""
    return re.findall(r'assignment: \\"([0-9:]+)\\"', json.dumps(messages))[-1]


def sql(query, *args):
    with sqlite3.connect(home / 'fab.db', timeout=60) as db:
        return db.execute(query, args).fetchall()


def stored(name):
    return sql('SELECT state FROM workstreams WHERE id=?', name)[0][0]


def pending(name):
    return [k for (k,) in sql("SELECT body->>'$.kind' FROM events e WHERE ws=? AND NOT EXISTS (SELECT 1 FROM steps WHERE event_seq=e.seq)", name)]


# The old fab starts three workstreams. Each has a builder at work.
server = serve('old-fab', '/old')
for name, stages in [('pr', ['build', 'gate', 'deliver']), ('result', ['build']), ('held', ['build', 'gate', 'deliver'])]:
    call(api + 'workstreams', dict(path=name, title=name, brief=f'fixture-{name}', repo=REPO, base='main', stages=stages,
                                   models={s: dict(model='gpt-4.1') for s in ['build', 'gate', 'report']}))
request('pr', 1)
reply('pr', 'write', filePath='change.txt', contents='made before the restart\n')
request('pr', 2)
reply('pr', 'commit', message='fixture: a change\n\nNot pushed yet.')
for name, n in [('pr', 3), ('result', 1), ('held', 1)]:
    request(name, n)
pids = {name: holder(name) for name in ['pr', 'result', 'held']}
builders = {name: until('its builder', lambda: ws(name)['agents'])[0]['handle'] for name in pids}
print(f'Old fab: holders {pids}, builders {builders}, one with an unpushed commit')

# This change's fab takes over the same home. One state now has something the
# old factory would drop.
os.kill(int(Path('/tmp/server').read_text()), signal.SIGTERM)
server.wait(timeout=60)
sql("UPDATE workstreams SET state=json_set(state,'$.repoId','did:plc:fixture') WHERE id='held'")
server = serve('fab', '/fab')
assert {name: holder(name) for name in pids} == pids
for name in pids:
    until('its builder at work', lambda: [(a['handle'], a['state']) for a in ws(name)['agents']] == [(builders[name], 'RUNNING')])
    assert ws(name)['session'] == 'held'
print('New fab: the same holders, with the same builders at work')
assert call(api + 'workstreams/pr/diffstat') == dict(builder=builders['pr'], diffstat=None)
print('Diffstat: nothing, and no error')

before = stored('held')
call(api + 'workstreams/held/steer', dict(text='held-steer-fixture'))
until('the refusal', lambda: 'predates the saved state' in (ws('held')['workstream'].get('error') or ''))
time.sleep(5)
assert stored('held') == before and pending('held') == ['steer'] and len(call(fixture)['calls']['held']) == 1
print('A state that needs version 3: refused, unchanged, its steer pending')

call(api + 'workstreams/pr/steer', dict(text='late-steer-fixture'))
n = steered('pr', 3, 'late-steer-fixture')
reply('pr', 'writeNote', id='after', kind='DECISION', text='Written after the restart')
request('pr', n + 1)
assert call(api + 'notes/pr%2Fafter')['note']['text'] == 'Written after the restart'
print('A steer after the restart reaches the old builder, and its notes arrive')

branch = 'fab/pr/change'
reply('pr', 'push', branch=branch)
# The old session asks through the new fab, and hears its answer.
prompt = until('its request to push', lambda: call(api + 'prompts')['prompts'])[0]
assert (prompt['ws'], prompt['kind']) == ('pr', 'git-push-remote'), prompt
call(api + 'prompts/pr/' + quote(prompt['id'], safe=''), dict(approval='session'), raw=True)
answer = last(request('pr', n + 2))
assert 'CREATED' in answer, answer
reply('pr', 'openPullRequest', branch=branch, base='main', title='A change', body='Made across a restart.')
answer = last(messages := request('pr', n + 3))
assert '/pull/1' in answer, answer
reply('pr', 'submit', assignment=assignment(messages), report='Made across a restart')
answer = last(request('pr', n + 4))
assert 'Submitted pr' in answer, answer
assert holder('pr') == pids['pr']
reply('pr')
d = until('the wait for a merge', lambda: (d := ws('pr'))['session'] == 'released' and d)
state, seen = json.loads(stored('pr')), call(fixture)
pr = state['prs'][0]
assert d['workstream']['phase'] == 'deliver' and not d['questions'] and state['synced'] == 1 and len(state['prs']) == 1, d
assert [g['verdict'] for g in state['gates']] == ['PASS'] and pr['head'] == state['gates'][0]['head'] and not pr['draft'], state
assert seen['writes'] == ['create', 'edit', 'ready'] and 'fab:footer:start' in seen['pulls'][0]['body'] and not seen['pulls'][0]['draft'], seen['pulls']
assert [a['handle'] for a in d['agents'] if a['role'] == 'builder'] == [builders['pr']], d['agents']
assert state['report']['status'] == 'done' and len(d['reports']) == 1, state['report']
assert b'Delivered by the old session' in call('http://127.0.0.1:7070' + d['reports'][0]['url'], raw=True)
print('PR: pushed, opened, submitted, reviewed, marked ready and reported in the old session; waiting for the merge')

reply('result', 'writeNote', id='measured', kind='RESULT', text='Measured')
messages = request('result', 2)
citation = call(api + 'notes/result%2Fmeasured')['note']['citation']
reply('result', 'finishWithResults', assignment=assignment(messages), html='<!doctype html><h1>Measured by the old session</h1>', description='Measured.', evidence=[citation])
answer = last(request('result', 3))
assert 'Finish submitted' in answer, answer
assert holder('result') == pids['result']
reply('result')
d = until('done', lambda: (d := ws('result'))['workstream']['phase'] == 'done' and d['reports'] and d)
assert [a['handle'] for a in d['agents']] == [builders['result']], d['agents']
assert b'Measured by the old session' in call('http://127.0.0.1:7070' + d['reports'][0]['url'], raw=True)
print('Build only: finished with results, and done with its report')

# Nothing was lost by the refusal: without that field, the steer goes on.
assert stored('held') == before and pending('held') == ['steer'] and holder('held') == pids['held']
sql("UPDATE workstreams SET state=json_remove(state,'$.repoId') WHERE id='held'")
call(api + 'workstreams/held/tick', {})
steered('held', 1, 'held-steer-fixture')
until('its step', lambda: not pending('held'))
assert [a['handle'] for a in ws('held')['agents']] == [builders['held']] and holder('held') == pids['held']
print('Once that state needs only version 2, the same session takes its steer')
