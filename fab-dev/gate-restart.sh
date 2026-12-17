#!/bin/sh
set -eu
# Run only inside the isolated gateRestart container.
test -f /tmp/gate-fixture && test "$FAB_HOME" = /tmp/probe && test ! -e "$FAB_HOME" || exit 1
api=http://127.0.0.1:7070/v1/workstreams
ws=$api/restart
info=$FAB_HOME/sessions/restart.json
fail() {
  tail -15 /tmp/serve.log | cut -c1-300
  tail -8 "$FAB_HOME/sessions/restart.log" | cut -c1-300
  curl -sf "$ws" | jq -c '{workstream,agents,failure:.state.failure,incomplete:.state.incomplete}' | cut -c1-1400
  exit 1
}
serve() {
  dagger api with-session sh -c 'echo $$ > /tmp/serve.pid; exec fab serve --listen 127.0.0.1:7070 --tick 0 --tick-deliver 0 --grace 0' >>/tmp/serve.log 2>&1 &
  pid=$!
  for i in $(seq 90); do curl -sf "$api" >/dev/null && return; sleep 1; done
  fail
}
waitfor() {
  for i in $(seq 55); do
    curl -sf "$ws" >/tmp/detail
    jq -e "$1" /tmp/detail >/dev/null && return
    jq -e '.workstream.phase=="failed" or .workstream.error!="" and .workstream.error!=null or (.state.incomplete|length)>0' /tmp/detail >/dev/null && fail
    sleep 1
  done
  fail
}
serve
curl -sf --json '{"title":"Restart","path":"restart","repo":"vito/agents","model":"recording/W10="}' "$api" >/dev/null || fail
for role in finder editor; do
  count=2
  [ "$role" = finder ] || count=3
  waitfor "[.agents[] | select(.waiting and .state==\"RUNNING\" and (.name|startswith(\"r1/$role\")))] | length == $((4-count))"
  for i in $(seq 25); do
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
  curl -sf "$ws/reviews" | jq -e --slurpfile old /tmp/r 'length==1 and .[0].run==$old[0][0].run and .[0].handles==$old[0][0].handles' >/dev/null || fail
  echo "Rejoined $role"
done
waitfor '.workstream.phase=="deliver" and (.log|tostring|contains("Delivered once"))'
jq -e '(.state.gates|length)==1 and .state.lastGate.verdict=="PASS" and (.agents|length)==4' /tmp/detail >/dev/null || fail
curl -sf "$ws/reviews" | jq -e 'length==1 and .[0].sealed and (.[0].entries|length)==6' || fail
python3 - <<'PY'
import json, sqlite3
with sqlite3.connect('/tmp/probe/fab.db') as db:
    steps = [json.loads(row[0]) for row in db.execute('select result from steps')]
    assert sum('Delivered once' in step.get('notes', []) for step in steps) == 1
    assert db.execute("select count(*) from feed where type='agent.added'").fetchone() == (4,)
    assert not db.execute('select 1 from held_steps').fetchall()
PY
echo "One PASS, six submissions, one delivery"
