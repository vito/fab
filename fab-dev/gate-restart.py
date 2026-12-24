"""Prepare an isolated dev client, never the live workspace or owner's home."""
from pathlib import Path
import subprocess


assert Path.cwd() == Path('/fab') and Path('/tmp/gate-fixture').exists()


def patch(name, old, new):
    file = Path(name + '/main.dang')
    source = file.read_text()
    assert old in source, old
    file.write_text(source.replace(old, new, 1))


# Stand in for the push and the external PR write. Keep the actual Gate
# step, role composition, tools, callbacks, screening and verdict.
patch('factory', 'self.writer = e.writer', '''self.writer = e.writer
    if (e.kind == "created") {
      s.privateRepo = false
      s.prs = [Pull(repo: "vito/agents", headRepo: "vito/agents", branch: "fab/restart/1-probe", base: "main", baseOid: "bde7479d46be481a5735e73c164b53064850cb3d", head: "322af2b1bd70168d4f02790e80e902518eb307fc", number: 7, state: "OPEN", ownership: "external")]
      if (s.workstream.wsid.hasPrefix("deleted")) {
        let g = LastGate(build: 1, round: 2, snapshot: activeLayers(s), verdict: "PASS")
        s.lastGate = g
        s.round.gate = 2
        s.synced = 1
        s.report = ReportRun(round: 2, status: "written")
        return JSON.encode(Step(state: s).move("build", "fixture").move("gate", "fixture").move("deliver", "fixture").andTick)
      }
      let h = llm(model: "recording/W10=").spawn(name: "builder").handle
      s.agents = [AgentRef(role: "builder", handle: h)]
      s.round.build = 1
      s.prs = s.prs.map { p =>
        p.assigned = true
        p.pinnedHead = if (s.workstream.wsid == "metadata") { p.head } else { p.baseOid }
        p
      }
      return JSON.encode(building(Step(state: s).move("build", "fixture"), Observed(builderState: "IDLE"), handoff: "Verified the PR"))
    }
    ''')
patch('factory', 'let live = readPulls(s, gh) rescue', '''if (!s.workstream.wsid.hasPrefix("deleted") and !s.workstream.wsid.hasPrefix("drift")) { return Observed(notes: ["Delivered once"]) }
    let live = readPulls(s, gh) rescue''')
patch('factory', 'let d = decide(s, e, o, prov)', '''if (o.notes.contains("Delivered once")) { return JSON.encode(Step(state: s).note("Delivered once")) }
    let d = decide(s, e, o, prov)''')
patch('factory', 'JSON.decode(github(s, gh).observe(JSON.encode(tracked)))', '''tracked.map { p =>
      let live = p
      if (s.workstream.wsid.hasPrefix("drift") and s.round.gate > 0) { live.head = "new-head" }
      if (s.workstream.wsid.hasPrefix("deleted")) {
        if (s.workstream.wsid != "deleted-open") { live.state = "MERGED" }
        if (s.workstream.wsid != "deleted") { live.head = "different" }
      }
      live
    }''')
# The reporter is the factory's own spawn. Refuse any but its setting.
patch('factory', 'let handle = base.spawn(name: "reporter-"', '''if (base.model != "recording/WyBd" or base.reasoningEffort != "medium") { raise `reporter got ${base.model} ${base.reasoningEffort}` }
    let handle = base.spawn(name: "reporter-"''')

# Build a recording from each role's exact system prompts and task. Only
# the test recorder has this tool. Keep the turn open after journalling.
patch('reviewer', 'let h = bound.spawn(name: name, expertise: exp).handle rescue', '''
    let seed = bound.spawn(name: "seed-" + name, expertise: exp).handle
    let sent = Dagger.agent(handle: seed).send(task).ref
    let prefix = JSON.encode(Dagger.agent(handle: seed).wait.messages.{{role, origin.{{kind, agentName, ref, replyTo}}, content.{{kind, text}}}})
    Dagger.agent(handle: seed).stop
    let call = {{kind: "TOOL_CALL", callId: "fixture", toolName: "exercise", arguments: "{}"}}
    let recording = prefix.trimSuffix("]") + "," + JSON.encode({{role: "ASSISTANT", content: [call]}}) + `,{"role":"USER","content":[{"kind":"TOOL_RESULT","callId":"fixture","text":"ok"}]},{"role":"ASSISTANT","content":[{"kind":"TEXT","text":"done on ${bound.model} ${bound.reasoningEffort}"}]}]`
    let h = bound.withModel("recording/" + recording.toBase64).spawn(name: name, expertise: exp).handle rescue''')
patch('reviewer/recorder', '# Coordinator only, never a tool.', '''
  exercise: String! @cache(policy: FunctionCachePolicy.NEVER) {
    if (size == 0) {
      recordFinding("Probe", "Test", Severity.NIT, "Fix", true, ["agents-dev/readonly.dang"], [56], ["# A builder can publish with Committer while Contributor stays read-only."])
    } else {
      let severity = if (path.contains("block/")) { Severity.IMPORTANT } else { Severity.NIT }
      classifyFinding(if (size == 4) { [1, 2, 3, 4] } else { [1, 2] }, 1, severity, true, "One issue")
    }
    let delay = if (path.contains("block/") or path.contains("/drift/") or path.contains("/report/") or path.contains("/remove-deliver/")) { "1" } else if (path.contains("/controls/")) { "12" } else if (size > 0) { "25" } else { "38" }
    let wait = container.from("alpine:3.22").withEnvVariable("RUN", Random.string).withExec(["sleep", delay]).stdout
    completeReview(if (size == 0) { 1 } else { size })
    "ok"
  }
''')
if not Path('.git').exists():
    subprocess.run('git init -q && git add -A && git -c user.name=dev -c user.email=dev@example.org commit -qm probe', shell=True, check=True)
