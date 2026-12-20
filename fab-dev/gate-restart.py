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
      if (s.workstream.wsid.hasPrefix("deleted")) {
        s.plan = Plan(layers: [Layer(layer: 1, branch: "topic", head: "reviewed")])
        s.prs = [Pull(repo: "vito/agents", branch: "topic", layer: 1, number: 7, state: "OPEN")]
        s.round.gate = 2
        s.synced = 1
        s.report = ReportRun(round: 2, status: "written")
        return JSON.encode(Step(state: s).move("build", "fixture").move("gate", "fixture").move("deliver", "fixture").andTick)
      }
      s.plan = Plan(layers: [Layer(branch: "fab/restart/1-probe")])
      let h = llm(model: "recording/W10=").spawn(name: "builder").handle
      s.agents = [AgentRef(role: "builder", handle: h)]
      return JSON.encode(Step(state: s).move("build", "fixture").move("gate", "fixture").andTick)
    }
    ''')
patch('factory', 'return observeDeliver(s, prov, false)', 'return Observed(notes: ["Delivered once"])')
patch('factory', 'let d = decide(s, e, o, prov)', '''if (o.notes.contains("Delivered once")) { return JSON.encode(Step(state: s).note("Delivered once")) }
    let d = decide(s, e, o, prov)''')
patch('factory', 'l.head = lsRemote(hr, "refs/heads/" + l.branch)',
      'l.head = if (s.workstream.wsid.hasPrefix("deleted")) { "" } else if (s.workstream.wsid.hasPrefix("drift") and s.round.gate > 0) { "new-head" } else { "322af2b1bd70168d4f02790e80e902518eb307fc" }')
patch('factory', 'let pullAction(s: State!, a: LayerAction!, fakeGh: File = null): Pull! {\n    let tok = if (fakeGh != null)', '''let pullAction(s: State!, a: LayerAction!, fakeGh: File = null): Pull! {
    if (s.workstream.wsid.hasPrefix("deleted")) {
      if (a.action != "view") { raise "expected read only" }
      return Pull(repo: "vito/agents", branch: a.branch, layer: a.layer, number: a.number,
        state: if (s.workstream.wsid == "deleted-open") { "OPEN" } else { "MERGED" },
        head: if (s.workstream.wsid == "deleted-other") { "different" } else { "reviewed" })
    }
    let tok = if (fakeGh != null)''')
patch('factory', 'base: baseHead(snapshot)', 'base: "bde7479d46be481a5735e73c164b53064850cb3d"')

# Build a recording from each role's exact system prompts and task. Only
# the test recorder has this tool. Keep the turn open after journalling.
patch('reviewer', 'let h = bound.spawn(name: name, expertise: exp).handle rescue', '''
    let seed = bound.spawn(name: "seed-" + name, expertise: exp).handle
    let sent = Dagger.agent(handle: seed).send(task).ref
    let prefix = JSON.encode(Dagger.agent(handle: seed).wait.messages.{{role, origin.{{kind, agentName, ref, replyTo}}, content.{{kind, text}}}})
    Dagger.agent(handle: seed).stop
    let call = {{kind: "TOOL_CALL", callId: "fixture", toolName: "exercise", arguments: "{}"}}
    let recording = prefix.trimSuffix("]") + "," + JSON.encode({{role: "ASSISTANT", content: [call]}}) + `,{"role":"USER","content":[{"kind":"TOOL_RESULT","callId":"fixture","text":"ok"}]},{"role":"ASSISTANT","content":[{"kind":"TEXT","text":"done"}]}]`
    let h = bound.withModel("recording/" + recording.toBase64).spawn(name: name, expertise: exp).handle rescue''')
patch('reviewer/recorder', '# Coordinator only, never a tool.', '''
  exercise: String! @cache(policy: FunctionCachePolicy.NEVER) {
    if (size == 0) {
      recordFinding("Probe", "Test", Severity.NIT, "Fix", true, ["agents-dev/readonly.dang"], [56], ["# A builder can publish with Committer while Contributor stays read-only."])
    } else {
      let severity = if (path.contains("block/")) { Severity.IMPORTANT } else { Severity.NIT }
      classifyFinding([1, 2], 1, severity, true, "One issue")
    }
    let delay = if (path.contains("block/") or path.contains("/drift/") or path.contains("/remove-deliver/")) { "1" } else if (path.contains("/controls/")) { "12" } else if (size > 0) { "25" } else { "38" }
    let wait = container.from("alpine:3.22").withEnvVariable("RUN", Random.string).withExec(["sleep", delay]).stdout
    completeReview
    "ok"
  }
''')
if not Path('.git').exists():
    subprocess.run('git init -q && git add -A && git -c user.name=dev -c user.email=dev@example.org commit -qm probe', shell=True, check=True)
