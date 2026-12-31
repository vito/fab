// A synthetic /v1/token-usage/summary, for both versions of the Usage page.

// Keep the same mix of new material and occasional full reads of fresh
// context, but remove a recurring warm-call input cost halfway through.
export function activity(sparse = false) {
  const since = '2026-12-17T18:00:00Z', until = '2026-12-18T18:00:00Z';
  const group = () => ({ uncached: 0, reads: 0, writes: 0, output: 0, agents: 0, covered: 0, calls: 0, missing: 0, warm: 0, warmInput: 0 });
  const total = group(), agents = [], streams = {};
  const paths = ['atlas/search', 'orbit/sync', 'atlas/exports', 'kite/logs', 'kite/onboarding', 'orbit/compiler',
    'orbit/retry', 'atlas/import', 'kite/metrics', 'atlas/filters', 'orbit/runner', 'kite/history'];
  const routes = [
    { provider: '', model: 'gpt-5' }, { provider: 'openai-codex', model: 'gpt-5' },
    { provider: '', model: '' }, null, { provider: 'openrouter', model: 'vendor/large+beta' },
    { provider: 'anthropic', model: 'claude-sonnet-4-5' },
  ];
  if (sparse) paths.push('cedar/paging', 'kite/editor', 'atlas/icons', 'orbit/links', 'cedar/jobs', 'atlas/mobile',
    'kite/queries', 'cedar/transfers', 'atlas/archive', 'orbit/reader', 'atlas/export/shipping-labels', 'cedar/cloud');
  const size = sparse ? 10 : 5;
  for (let i = 0; i < paths.length * size; i++) {
    const id = Math.floor(i / size), ws = paths[id];
    const configured = routes[id % routes.length];
    const role = ['builder', 'finder', 'finder', 'editor', 'report'][i % 5];
    const round = ['editor', 'finder'].includes(role) ? 'r1' : '';
    const created = new Date(Date.parse(since) + i * (sparse ? 350000 : 1300000)).toISOString();
    const stream = streams[ws] ??= { total: group(), parts: {}, configured };
    const part = stream.parts[round || role] ??= group();
    const agent = { ws, key: 'agent' + i, role, round, created, configured, series: [], total: group() };
    agents.push(agent);
    const length = 10 + (i * 17 + i * i) % 27 + (i % 5 === 0 ? 16 : 0) + (i >= 30 ? 6 : 0);
    const missing = sparse && (id === 20 || i % 7 < 4);
    let context = (i === 124 ? 500000 : 21000) + i * 1021 % 14000;
    for (let j = 0; j < length; j++) {
      if (missing) { agent.series.push(null); break; }
      const cold = !j || (j === 23 && i % 5 === 0);
      const fresh = 180 + (j * 907 + i * 1031) % 1120 + (j % 11 === 7 ? 4600 : 0);
      const writeCache = sparse ? id % 6 === 5 : i % 13 === 3;
      const writes = writeCache ? (cold ? context : fresh) : 0;
      const input = cold ? context - writes : fresh - writes + (id < paths.length / 2 ? 6000 : 0);
      const output = 100 + (j * 121 + i * 317) % 870;
      agent.series.push(i === 44 && j === 4 ? null : [input, cold ? 0 : context, writes, output]);
      context += fresh + output;
    }
    for (const g of [total, stream.total, part, agent.total]) {
      g.agents++; if (!missing) g.covered++;
      for (const call of agent.series) {
        if (!call) { g.missing++; continue; }
        const [input, reads, writes, output] = call;
        g.calls++; g.uncached += input; g.reads += reads; g.writes += writes; g.output += output;
        if (reads) { g.warm++; g.warmInput += input; }
      }
    }
  }
  return { since, until, total, agents, streams, archives: agents.length, omitted: 0, invalid: 0, live: 0, unavailable: 0 };
}
