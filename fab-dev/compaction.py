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
# threshold, so Dagger asks for a summary before the next step (see requests).
# An engine without compaction (COMPACTIONS=0) never asks.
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
# Then the same turn from a chief, with its long text in the replies, and its
# next turn, which must continue from the context this one ended with.
CHIEF = [(f'{text} {filler.strip()}', 'notes', dict(scope='none'), usage) if tool else (text, tool, args, usage)
         for text, tool, args, usage in TURN]
NEXT = ('step 6', None, None, (1000, 28_000, 10))
SCRIPT = TURN + CHIEF + [NEXT]


class Provider(BaseHTTPRequestHandler):
    calls = []  # each request's tools and messages

    def do_GET(self):
        self.send_response(200)
        self.end_headers()
        self.wfile.write(json.dumps(self.calls).encode())

    def do_POST(self):
        data = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
        n = len(self.calls)
        self.calls.append((data.get('tools'), data['messages']))
        if n >= len(SCRIPT):
            self.send_error(400, 'unexpected request')
            return
        text, tool, args, (uncached, cached, output) = SCRIPT[n]
        if n >= len(TURN) and text.startswith('summary'):
            time.sleep(5)  # long enough to see it running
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


def settled(url, frames):
    """The conversation once its turn is over, collecting what it streamed meanwhile."""
    for _ in range(180):
        d = call(url + '?omit=0')  # not only from the last compaction
        if d['conversation']['state'] != 'running':
            break
        with urlopen(url + '/live', timeout=65) as r:
            for line in r:
                if line.startswith(b'data: {'):
                    frames.append(json.loads(line[6:]))
        time.sleep(1)
    assert d['conversation']['state'] == 'idle', d
    return d['messages']


def requests(script):
    """The requests the provider got, and the first line of what each handoff added.

    These conversations fit the window, so a handoff is the request the next
    step would make, plus a last user message asking for the summary. (One too
    large for that is sent as a transcript, without tools; not covered here.)
    """
    calls = call('http://provider:8080/')
    assert len(calls) == len(script), (len(calls), [t[0][:40] for t in script])
    assert all(tools for tools, _ in calls), [bool(tools) for tools, _ in calls]
    handoffs = {i for i, t in enumerate(script) if t[0].startswith('summary')}
    asked = []
    for i in sorted(handoffs):
        (tools, before), (offered, handoff), (resumed, after) = calls[i - 1:i + 2]
        assert tools == offered == resumed, (i, [[t['function']['name'] for t in ts] for ts in (tools, offered, resumed)])
        # The step before it verbatim, system prompt included, then that step's
        # reply and tool result, which the next step gets too.
        added = handoff[len(before):]
        assert handoff[:len(before)] == before, (i, before, handoff)
        assert [m['role'] for m in added] == ['assistant', 'tool', 'user'], (i, added)
        reply, result, (_, instruction, _, _) = context(added)
        assert reply[1] == script[i - 1][0] and [c[0] for c in reply[2]] == [result[3]], (i, reply, result)
        assert context(after)[-2:] == [reply, result], (i, added, after)
        asked.append(instruction.strip().splitlines()[0])
    for i, (_, messages) in enumerate(calls):
        assert i in handoffs or not mentions(messages, asked), (i, asked, messages)
    return calls, asked


def mentions(messages, lines):
    """Whether any of the lines is anywhere in the messages, whatever their shape."""
    return any(json.dumps(line)[1:-1] in json.dumps(messages) for line in lines)


def context(messages):
    """A request's messages, without the system prompt or how their text is split up."""
    def text(content):
        return content if isinstance(content, str) else ''.join(part['text'] for part in content or [])
    return [(m['role'], text(m.get('content')), [(c['id'], c['function']['name'], json.loads(c['function']['arguments']))
                                                 for c in m.get('tool_calls') or []], m.get('tool_call_id'))
            for m in messages if m['role'] not in ('system', 'developer')]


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
_, asked = requests(TURN)
assert len(asked) == compactions, asked
assert not stored and usage['live'] == 1
check(shown, usage, report)
assert not mentions(shown['messages'], asked), (asked, shown['messages'])
print(f'{compactions} compactions in one turn: every message once, each summary in place, usage matches the engine')

question, frames = 'compaction-fixture-question', []
chat = api + 'conversations/' + call(api + 'conversations', dict(text=question, model='gpt-4.1'))['conversation']['id']
said = settled(chat, frames)
want = [('USER', question)]
for text, tool, *_ in CHIEF:
    want.append(('ASSISTANT', text) if text.startswith('step') else ('SUMMARY', ''))
    if tool:
        want.append(('USER', ''))
assert [(m['role'], m['text']) for m in said] == want, [(m['role'], m['text'][:40]) for m in said]
assert not any(b.get('errored') for m in said for b in m['blocks']), said
assert 'summary' not in json.dumps(said)  # Dagger's note to the model
_, asked = requests(TURN + CHIEF)
assert len(asked) == 2 * compactions and not mentions(said, asked), (asked, said)
# Each compaction shows while it runs, by the time what precedes it is saved.
seen = {f['base']: f['compaction']['mode'] for f in frames if f.get('compaction')}
assert bool(seen) == bool(compactions), seen
assert all(seen.get(i) == 'auto' for i, (role, _) in enumerate(want) if role == 'SUMMARY'), (seen, frames[-5:])
print(f'{compactions} compactions in a chief turn: finished with every step, and each compaction saved and shown live')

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

assert call(chat + '?omit=0')['messages'] == said
# By default it starts at the last compaction, under the question.
d = call(chat)
start = max((i for i, (role, _) in enumerate(want) if role == 'SUMMARY'), default=1)
assert d['messages'] == said[:1] + said[start:] and d['omitted']['messages'] == start - 1, d['omitted']
call(chat + '/messages', dict(text='and then?'))
assert [(m['role'], m['text']) for m in settled(chat, [])] == want + [('USER', 'and then?'), ('ASSISTANT', NEXT[0])]
calls, _ = requests(SCRIPT)
before, after = context(calls[-2][1]), context(calls[-1][1])
assert after == before + [('assistant', TURN[-1][0], [], None), ('user', 'and then?', [], None)], (before, after)
print('The next chief turn continues from exactly the context the last one ended with')
