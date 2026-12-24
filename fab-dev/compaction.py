"""Only in the isolated compaction probes. The engine calls this fake provider."""
import json
import os
import signal
import subprocess
import sys
import time
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
from urllib.error import HTTPError, URLError
from urllib.request import Request, urlopen

# One builder turn. Twice, a request reports more than Dagger's default 400k
# threshold, so Dagger asks for a summary (a request without tools) before the
# next step. An engine without compaction (COMPACTIONS=0) never asks.
# (text, tool, its arguments, (input, cached reads, output))
filler = 'orders,total\n' * 500
TURN = [
    ('step 1', 'write', dict(filePath='a.txt', contents=filler), (1000, 0, 20)),
    ('step 2', 'read', dict(filePath='a.txt'), (2000, 400_000, 30)),
    ('summary 1', None, None, (309_000, 0, 2812)),
    ('step 3', 'write', dict(filePath='b.txt', contents=filler), (29_000, 0, 40)),
    ('step 4', 'read', dict(filePath='b.txt'), (1000, 404_000, 50)),
    ('summary 2', None, None, (305_000, 5000, 3140)),
    ('step 5', None, None, (1000, 27_000, 60)),
]
compactions = int(os.environ['COMPACTIONS'])
if not compactions:
    TURN = [t for t in TURN if t[0].startswith('step')]


class Provider(BaseHTTPRequestHandler):
    calls = []  # whether each request offered tools

    def do_GET(self):
        self.send_response(200)
        self.end_headers()
        self.wfile.write(json.dumps(self.calls).encode())

    def do_POST(self):
        data = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
        n = len(self.calls)
        self.calls.append(bool(data.get('tools')))
        if n >= len(TURN):
            self.send_error(400, 'unexpected request')
            return
        text, tool, args, (uncached, cached, output) = TURN[n]
        delta, finish = dict(content=text), 'stop'
        if tool:
            name = next(t['function']['name'] for t in data['tools']
                        if t['function']['name'].split('_')[-1] == tool)
            delta['tool_calls'] = [dict(index=0, id=f'call_{n}', type='function',
                                        function=dict(name=name, arguments=json.dumps(args)))]
            finish = 'tool_calls'
        usage = dict(prompt_tokens=uncached + cached, completion_tokens=output, total_tokens=uncached + cached + output,
                     prompt_tokens_details=dict(cached_tokens=cached))
        self.send_response(200)
        self.send_header('Content-Type', 'text/event-stream')
        self.end_headers()
        base = dict(id='fixture', object='chat.completion.chunk', created=1, model=data['model'])
        for chunk in [dict(choices=[dict(index=0, delta=dict(role='assistant', **delta), finish_reason=None)]),
                      dict(choices=[dict(index=0, delta={}, finish_reason=finish)]),
                      dict(choices=[], usage=usage)]:
            self.wfile.write(f'data: {json.dumps(dict(base, **chunk))}\n\n'.encode())
        self.wfile.write(b'data: [DONE]\n\n')


if sys.argv[1:] == ['provider']:
    HTTPServer(('', 8080), Provider).serve_forever()

home = Path('/tmp/compaction')
assert os.environ['FAB_HOME'] == str(home) and not home.exists()
api = 'http://127.0.0.1:7070/v1/'
ws = api + 'workstreams/compact'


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


def read(handle):
    """What Fab shows of the agent: its transcript and its usage."""
    agent = call(api + 'agents/' + handle)
    assert not agent.get('messagesError'), agent['messagesError']
    usage = call(api + 'token-usage/summary?window=all&ws=compact')
    report = call(api + 'token-usage?since=2000-01-01T00:00:00Z&until=2100-01-01T00:00:00Z&live=1')['report']
    shown = {k: agent[k] for k in ['messages', 'lastReply', 'tokenUsage']}
    return shown, usage, report, agent.get('storedAt')


def check(shown, usage, report):
    # Every original message once, in order, with each summary where the
    # engine made it: after the result of the call that crossed the threshold.
    work = [m for m in shown['messages'] if m['role'] in ('ASSISTANT', 'SUMMARY')
            or any(b['kind'] == 'TOOL_RESULT' for b in m['blocks'])]
    want = []
    for text, tool, *_ in TURN:
        want.append(('ASSISTANT' if text.startswith('step') else 'SUMMARY', text))
        if tool:
            want.append(('USER', ''))
    assert [(m['role'], m['text']) for m in work] == want, [(m['role'], m['text'][:40]) for m in shown['messages']]
    assert sum('compaction-fixture-brief' in m['text'] for m in shown['messages']) == 1
    # What the messages add up to is what the engine says it spent.
    for key, total in shown['tokenUsage'].items():
        assert sum(m['tokenUsage'][key] for m in shown['messages']) == total, (key, total)
    agent, = usage['agents']
    assert agent['series'] == [[u, r, 0, o] for *_, (u, r, o) in TURN], agent['series']
    assert agent.get('compactions') == ([2, 5] if compactions else None), agent
    for group in [usage['total'], usage['streams']['compact']['total'], agent['total']]:
        assert (group.get('compactions', 0), group['calls'], group['missing']) == (compactions, len(TURN), 0), group
        assert group['uncached'] == shown['tokenUsage']['inputTokens'], group
        assert group['reads'] == shown['tokenUsage']['cachedTokenReads'], group
        assert group['output'] == shown['tokenUsage']['outputTokens'], group
    assert ('7 measured calls · 2 compactions\n' if compactions else '5 measured calls\n') in report, report


server = serve()
call(api + 'workstreams', dict(path='compact', title='Compact', brief='compaction-fixture-brief', repo='vito/fab',
                               models=dict(build=dict(model='gpt-4.1'))))
for _ in range(180):
    d = call(ws)
    if d['workstream']['phase'] == 'failed' and d['questions']:  # no handoff from the synthetic assistant
        break
    time.sleep(1)
handle = d['agents'][0]['handle']
assert d['agents'][0]['state'] == 'IDLE', d['agents']
shown, usage, report, stored = read(handle)
offered = call('http://provider:8080/')
assert offered == [t[0].startswith('step') for t in TURN], (offered, d['workstream'], d['state'].get('failure'))
assert not stored and usage['live'] == 1
check(shown, usage, report)
print(f'{compactions} compactions in one turn: every message once, each summary in place, usage matches the engine')

preview = call(ws + '/abandon')
call(ws + '/abandon', dict(token=preview['token'], closeDraftPRs=False))
for _ in range(60):
    if not (home / 'sessions/compact.json').exists():
        break
    time.sleep(1)
os.kill(int(Path('/tmp/server').read_text()), signal.SIGTERM)
server.wait(timeout=60)
server = serve()
kept, usage, report, stored = read(handle)
assert stored and usage['live'] == 0 and call(ws)['agents'][0]['state'] == 'RELEASED'
assert kept == shown
check(kept, usage, report)
print('Released and restarted: same transcript, count and totals')
