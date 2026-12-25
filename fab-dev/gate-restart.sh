#!/bin/sh
set -eu
# Run only inside the isolated gateRestart container.
test -f /tmp/gate-fixture && test "$FAB_HOME" = /tmp/probe && test ! -e "$FAB_HOME" || exit 1
api=http://127.0.0.1:7070/v1/workstreams
ws=$api/restart
info=$FAB_HOME/sessions/restart.json
# Seconds to wait for what must happen: a gate's launch has taken over a minute
# on a busy runner. A workstream that failed doesn't wait (see waitfor).
patience=300
fail() {
  tail -15 /tmp/serve.log | cut -c1-300
  tail -8 "$FAB_HOME/sessions/restart.log" | cut -c1-300
  curl -sf "$ws" | jq -c '{workstream,agents,failure:.state.failure,incomplete:.state.incomplete}' | cut -c1-1400
  exit 1
}
serve() {
  dagger api with-session sh -c 'echo $$ > /tmp/serve.pid; exec fab serve --listen 127.0.0.1:7070 --tick 0 --tick-deliver 0 --grace 0' >>/tmp/serve.log 2>&1 &
  pid=$!
  for i in $(seq $patience); do curl -sf "$api" >/dev/null && return; sleep 1; done
  fail
}
waitfor() {
  for i in $(seq $patience); do
    curl -sf "$ws" >/tmp/detail
    jq -e "$1" /tmp/detail >/dev/null && return
    if [ "${2:-}" != retry ]; then
      jq -e '.workstream.phase=="failed" or .workstream.error!="" and .workstream.error!=null or (.state.incomplete|length)>0' /tmp/detail >/dev/null && fail
    fi
    sleep 1
  done
  fail
}
models='{"build":{"model":"recording/W10=","effort":"low"},"gate":{"model":"recording/W10=","effort":"high"},"report":{"model":"recording/WyBd","effort":"medium"}}'
stages='["build","gate","deliver"]'
create() {
  ws=$api/$1
  info=$FAB_HOME/sessions/$1.json
  curl -sf --json "{\"title\":\"Restart\",\"path\":\"$1\",\"repo\":\"vito/agents\",\"stages\":$stages,\"models\":$models}" "$api" >/dev/null || fail
}
interrupt() {
  for i in $(seq $patience); do test ! -s /tmp/$1 || break; sleep 1; done
  test -s /tmp/$1 || fail
  cp "$info" /tmp/before
  curl -sf "$ws" >/tmp/pre-$1
  # Exercise both shutdown paths against the very same pending call.
  # Keep the barrier up until the second serve has joined it.
  kill -TERM "$(cat /tmp/serve.pid)"
  wait "$pid" || :
  serve
  cmp -s /tmp/before "$info" || fail
  sleep 1
  kill -KILL "$(cat /tmp/serve.pid)"
  wait "$pid" || :
  rm /tmp/block-$1
  serve
  cmp -s /tmp/before "$info" || fail
  echo "Rejoined $1"
}
serve
touch /tmp/block-launched /tmp/block-between /tmp/block-delivered /tmp/block-sent
create restart
interrupt launched
jq -e '(.agents|length)==1 and .state.gateWork.run!=""' /tmp/pre-launched || fail
interrupt between
jq -e --slurpfile first /tmp/launched '.agents[1].handle==$first[0].agents[0].handle and (.agents|length)==2' /tmp/pre-between || fail
for role in finder editor; do
  count=2
  [ "$role" = finder ] || count=3
  waitfor "[.agents[] | select(.waiting and .state==\"RUNNING\" and (.name|startswith(\"r1/$role\")))] | length == $((4-count))"
  for i in $(seq $patience); do
    curl -sf "$ws/reviews" >/tmp/r
    jq -e "[.[0].entries[] | select(.kind!=\"complete\")] | length==$count" /tmp/r >/dev/null && break
    sleep 1
  done
  jq -e "[.[0].entries[] | select(.kind!=\"complete\")] | length==$count" /tmp/r >/dev/null || fail
  jq -c '[.agents[]|{name,handle,state,waiting}]' /tmp/detail
  cp "$info" /tmp/before
  if [ "$role" = finder ]; then
    kill -TERM "$pid"
  else
    # No grace or cleanup at all. Let the editor finish while the
    # listener is down, forcing its final callback through retry.
    kill -KILL "$(cat /tmp/serve.pid)"
    sleep 27
  fi
  wait "$pid" || :
  serve
  cmp -s /tmp/before "$info" || fail
  curl -sf "$ws" | jq -e --slurpfile old /tmp/detail '[.agents[].handle]==[$old[0].agents[].handle] and all(.agents[]; .state!="LOST")' >/dev/null || fail
  curl -sf "$ws/reviews" | jq -e --slurpfile old /tmp/r 'length==1 and .[0].run==$old[0][0].run and (.[0].entries[:($old[0][0].entries|length)]==$old[0][0].entries)' >/dev/null || fail
  echo "Rejoined $role"
done
interrupt delivered
waitfor '.workstream.phase=="deliver" and (.log|tostring|contains("Delivered once"))'
jq -e '(.state.gates|length)==1 and .state.lastGate.verdict=="PASS" and (.agents|length)==4' /tmp/detail >/dev/null || fail
curl -sf "$ws/reviews" | jq -e 'length==1 and .[0].sealed and (.[0].entries|length)==6' || fail
python3 - <<'PY'
import json, sqlite3
with sqlite3.connect('/tmp/probe/fab.db') as db:
    steps = [json.loads(row[0]) for row in db.execute('select result from steps')]
    assert sum('Delivered once' in step.get('notes', []) for step in steps) == 1
    assert db.execute("select count(*) from feed where type='agent.added'").fetchone() == (4,)
    assert not db.execute('select 1 from dispatches').fetchall()
PY
echo "One PASS, six submissions, one delivery"

create block
interrupt sent
jq -e '.state.pendingKickback and .state.lastGate.verdict=="BLOCK" and .state.round.kickbacks==0' /tmp/pre-sent || fail
# The builder has an empty recording: its repair turn will fail, not push.
waitfor '.state.round.kickbacks==1 and .state.round.repairGate==1'
python3 - <<'PY'
import json, sqlite3
calls = [json.loads(line.split(' ', 1)[1]) for line in open('/tmp/calls')]
assert sum(len(s.get('sends', [])) for s in calls)==1
assert sum('Delivered once' in s.get('notes', []) for s in calls)==1
with sqlite3.connect('/tmp/probe/fab.db') as db:
    assert db.execute('select count(*) from reviews').fetchone()==(2,)
    for ws in ('restart', 'block'):
        journal = json.loads(db.execute('select journal from reviews where ws=?',(ws,)).fetchone()[0])
        handles = {a['handle'] for a in journal['outcome']['agents']}
        assert len(handles)==3 and len(journal['entries'])==6
        assert handles == {h for (h,) in db.execute("select handle from agents where role='gate' and ws=?",(ws,))}
        assert handles == {a['handle'] for s in calls if (s['state'].get('gateWork') or {}).get('run')==journal['run'] for a in s['agents']}
PY
echo "One BLOCK, one repair send, one kick-back"

create metadata
waitfor '.workstream.phase=="deliver" and (.log|tostring|contains("Delivered once"))'
jq -e '.state.round.gate==0 and .state.lastGate==null and (.agents|length)==1' /tmp/detail || fail
curl -sf "$ws/reviews" | jq -e 'length==0' || fail
echo 'Unchanged handoff reached delivery with no reviewer launch or verdict'

for id in drift drift-block; do
  create "$id"
  waitfor '.workstream.phase=="failed" and (.state.failure.error|contains("moved from 322af2b"))'
  jq -e '(.state.gates|length)==1 and .state.round.kickbacks==0 and .state.lastGate.head!="new-head"' /tmp/detail || fail
done
echo "Head drift withheld delivery and repair"
create deleted
waitfor '.workstream.phase=="done" and .state.prs[0].state=="MERGED"'
for id in deleted-open deleted-other; do
  create "$id"
  waitfor '.workstream.phase=="failed" and (.state.failure.error|contains("322af2b"))'
done
echo 'Missing single ref accepted only for confirmed merge at reviewed SHA'

# Losing the engine result (not just the waiter) must not wedge the queue.
create lost
waitfor '.workstream.phase=="failed" and (.state.questions[0].text|contains("dispatch outcome unknown"))'
kill -TERM "$(cat /tmp/serve.pid)"; wait "$pid" || :
serve
waitfor '.workstream.phase=="failed" and (.state.questions|length)==1'
curl -sf "$ws/reviews" | jq -e 'length==1' || fail
choice=http://127.0.0.1:7070/v1/questions/lost:Q-1/answer
for answer in 'Already sent. Do not retry.' A 'Retry\nDo not retry'; do
  test "$(curl -s -o /tmp/rejection -w '%{http_code}' --json "{\"answer\":\"$answer\"}" "$choice")" = 400 || fail
done
curl -sf --json '{"answer":"Retry"}' "$choice" >/dev/null || fail
echo 'Lost receipt required explicit Retry'

create controls
waitfor '[.agents[]|select(.waiting and .state=="RUNNING")] | length==2'
for i in $(seq $patience); do
  curl -sf "$ws/reviews" | jq -e '[.[0].entries[] | select(.kind=="finding")] | length==2' >/dev/null && break
  sleep 1
done
h=$(jq -r '.agents[1].handle' /tmp/detail)
agent=http://127.0.0.1:7070/v1/agents/$h
curl -sS --fail-with-body --json '{}' "$agent/pause" || fail
kill -KILL "$(cat /tmp/serve.pid)"; wait "$pid" || :
serve
waitfor '.agents[1].state=="PAUSED" and .agents[1].waiting'
curl -sS --fail-with-body --json '{}' "$agent/stop" || fail
waitfor '.agents[1].state=="STOPPED" and (.agents[1].waiting|not)'
waitfor '(.state.incomplete|length)==1 and (.state.gates|length)==0'
echo "Pause survived restart. Stop prevented PASS."
kill -TERM "$(cat /tmp/serve.pid)"; wait "$pid" || :
serve
curl -sf --json "{\"expected\":$models,\"choice\":$(echo "$models" | jq -c '.gate={model:"recording/WyBd",effort:"max"}')}" "$ws/model" >/dev/null || fail
curl -sf --json '{"answer":"Rerun the gate"}' http://127.0.0.1:7070/v1/questions/controls:Q-1/answer >/dev/null || fail
waitfor '.workstream.phase=="deliver" and .state.lastGate.round==2' retry
jq -e '.state.lastGate.review.findings | length==1 and (.[0].sources|length)==4' /tmp/detail || fail
curl -sf "$ws/reviews" | jq -e 'length==2 and .[1].carryFrom==.[0].run and ([.[1].entries[] | select(.origin)]|length)==2' || fail
curl -sf 'http://127.0.0.1:7070/v1/findings?scope=controls' | jq -e '.findings | length==1 and .[0].first==1 and (.[0].last|contains("PASS")) and (.[0].detail|contains("INCOMPLETE"))' || fail
python3 - <<'PY'
import sqlite3
with sqlite3.connect('/tmp/probe/fab.db') as db:
    for ws, run, want in ('restart', 'r1/', 'done on recording/W10= high'), ('controls', 'r2/', 'done on recording/WyBd max'):
        agents = db.execute("select name, conversation from agents where role='gate' and ws=? and name like ?", (ws, run + '%')).fetchall()
        assert len(agents) == 3, agents
        for name, conversation in agents:
            assert want in (conversation or ''), (ws, name, (conversation or '')[-300:])
PY
echo "Every finder and editor ran on the gate's model, the next round on its new one"
echo 'Retry after restart and model change ruled on stopped and fresh submissions together.'

stages='["build","gate"]'
create report
waitfor '.workstream.phase=="done" and any(.agents[]; .role=="report")'
stages='["build","gate","deliver"]'
echo "The reporter ran on the report's model"

# The holder has a receipt but serve hasn't committed it. Delete retires
# that holder; crash before removing the ledger rows. A replacement must
# neither replay the write nor treat it as a successful step.
for phase in gate deliver; do
  key=launched
  [ "$phase" = gate ] || key=delivered
  rm -f /tmp/$key
  touch /tmp/block-$key
  create remove-$phase
  for i in $(seq $patience); do test ! -s /tmp/$key || break; sleep 1; done
  test -s /tmp/$key || fail
  seq=$(grep -Ff /tmp/$key /tmp/calls | cut -d' ' -f1)
  test -n "$seq" || fail
  token=$(curl -sf -X DELETE --json '{}' "$ws?preview=1" | jq -er .preview.token) || fail
  curl -s --max-time 60 -X DELETE --json "{\"token\":\"$token\"}" "$ws" && fail
  test ! -e "$info" || fail
  wait "$pid" || :
  rm /tmp/block-$key
  for attempt in 1 2; do
    serve
    waitfor '.workstream.phase=="failed" and [.state.questions[].kind]==["dispatch-lost"]'
    test "$(grep -c "^$seq " /tmp/calls)" = 1 || fail
    if [ "$attempt" = 1 ]; then kill -TERM "$(cat /tmp/serve.pid)"; wait "$pid" || :; fi
  done
  echo "Interrupted $phase deletion required confirmation across two restarts"
done
# One explicit Retry authorizes one more simulated delivery.
curl -sf --json '{"answer":"Retry"}' http://127.0.0.1:7070/v1/questions/remove-deliver:Q-1/answer >/dev/null || fail
waitfor '.workstream.phase=="deliver" and (.log|tostring|contains("Delivered once"))' retry
test "$(grep -F 'remove-deliver' /tmp/calls | grep -c 'Delivered once')" = 2 || fail
