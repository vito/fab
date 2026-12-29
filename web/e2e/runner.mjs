// What the machine had to give each spec: a timeout on a starved runner is a
// different problem from one on an idle runner, and a trace alone can't say.
import { readFile } from 'node:fs/promises';
import { availableParallelism, freemem, loadavg, totalmem } from 'node:os';

const read = path => readFile(path, 'utf8').then(text => text.trim(), () => '');

// Microseconds for which some task here waited for each resource, since boot
// (the container's if it has a cgroup of its own, else the machine's).
const stalled = () => Promise.all(['cpu', 'io', 'memory'].map(async resource => {
  const text = await read(`/sys/fs/cgroup/${resource}.pressure`) || await read(`/proc/pressure/${resource}`);
  return Number(text.match(/some .*total=(\d+)/)?.[1] ?? NaN);
}));

// watchRunner returns a function that says how starved we were since.
export async function watchRunner() {
  const [began, before] = [performance.now(), await stalled()];
  return async () => {
    const elapsed = performance.now() - began;
    const [cpu, io, memory] = (await stalled()).map((now, i) => {
      const share = (now - before[i]) / 1000 / elapsed;
      return Number.isNaN(share) ? 'an unknown share' : `${(share * 100).toFixed(0)}%`;
    });
    const gb = n => (n / 2 ** 30).toFixed(0);
    return [
      `${(elapsed / 1000).toFixed(1)}s`,
      `waiting for a CPU ${cpu} of it, for the disk ${io}, for memory ${memory}`,
      `load ${loadavg().map(n => n.toFixed(1)).join(' ')} on ${availableParallelism()} CPUs`,
      `${gb(freemem())} of ${gb(totalmem())} GB free`,
      `cpu.max ${await read('/sys/fs/cgroup/cpu.max') || 'none'}`,
    ].join(', ');
  };
}
