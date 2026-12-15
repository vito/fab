"""Score only after the editor has stopped. No model or checkout access."""
import collections
import datetime
import hashlib
import json
from pathlib import Path
import sys


def load(path):
    return json.loads(Path(path).read_text())


cases = {c['name']: c for c in load('cases.json')}
key = load('key.json')


def expectations(case):
    selected = case['select']
    issues = {name: value for name, value in key[case['input']].items()
              if set(value[0]).intersection(selected)}
    by_number = {n: name for name, (numbers, _, _) in issues.items() for n in numbers}
    names = [by_number[n] for n in selected]
    wants = {v[1] for v in issues.values()}
    assert wants <= {'BLOCK', 'PASS', None} and (None not in wants or wants == {None})
    expected = None if None in wants else 'BLOCK' if 'BLOCK' in wants else 'PASS'
    return expected, issues, names


def score(row):
    case = cases[row['name']]
    expected, issues, names = expectations(case)
    gate = row['result'].get('gate') or {}
    verdict = gate.get('verdict', 'INCOMPLETE')
    if verdict not in ('PASS', 'BLOCK'):
        return 'INCOMPLETE', {}, [row['result'].get('error', 'No complete factory verdict')]
    review = gate['review']
    sources = review['verifiedSources']
    sections = {n: f['section'] for f in review['findings'] for n in f['sources']}
    votes = {n: r for r in review['rulings'] for n in r['findings']}
    if len(sources) != len(names) or set(votes) != set(range(1, len(names) + 1)):
        return 'INCOMPLETE', {}, ['Missing verified inputs or rulings']

    blocked = set()
    details = []
    for i, name in enumerate(names, 1):
        vote = votes[i]
        section = sections.get(sources[i-1], 'DISMISSED')
        lead = vote['lead']
        # Only a blocker led by this problem earns credit. A duplicate
        # may be dismissed; merging different problems cannot hide one.
        # Charging a non-blocker as part of a blocker is also an error.
        if section == 'IMPORTANT' and (lead == i or issues[name][1] == 'PASS'):
            blocked.add(name)
        details.append(f"#{i} {name}: {vote['severity'] or 'dismiss'} → {section} "
                       f"(lead {lead}, caused={vote.get('causedByChange')}) {vote['why']}")
    assert bool(blocked) == (verdict == 'BLOCK')
    scores = {}
    for name, (_, want, _) in issues.items():
        if want is None:
            scores[name] = 'inspect'
        elif name in blocked:
            scores[name] = 'correct' if want == 'BLOCK' else 'unnecessary'
        else:
            scores[name] = 'missed' if want == 'BLOCK' else 'correct'
    status = 'inspect' if expected is None else 'correct' if (
        expected == verdict and all(v == 'correct' for v in scores.values())) else 'wrong'
    return status, scores, details


def summarize(data):
    totals = collections.Counter()
    changes = collections.defaultdict(collections.Counter)
    arm = data.get('arm') or 'checkout'
    lines = [f"{data['revision']} · {arm} · {data['model']} (seconds; cost not supplied by Dagger)"]
    for row in data['rows']:
        case = cases[row['name']]
        expected, issues, _ = expectations(case)
        elapsed = datetime.datetime.fromisoformat(row['end']) - datetime.datetime.fromisoformat(row['start'])
        result = row['result']
        actual = (result.get('gate') or {}).get('verdict', 'INCOMPLETE')
        status, scores, details = score(row)
        totals[status] += 1
        totals.update('issues-' + value for value in scores.values())
        label = 'INCOMPLETE'
        if status != 'INCOMPLETE':
            # The same effective section can mask different editor judgments,
            # especially on a pre-existing issue or an incremental review.
            review = result['gate']['review']
            rulings = sorted(f"#{r['lead']} {r['severity']} caused={r.get('causedByChange')}"
                             for r in review['rulings'] if r['lead'])
            sections = ', '.join(f['section'] for f in review['findings'])
            label = f"{actual} {status} {scores} rulings [{', '.join(rulings)}] sections [{sections}]"
        changes[row['name']][label] += 1
        lines.append(f"\n{row['name']} expected {expected or 'manual'}: {label} · {elapsed.total_seconds()}s")
        if result.get('usage'):
            lines.append('  ' + str(result['usage']))
        lines.extend('  ' + d for d in details)
        for name, (_, want, reason) in issues.items():
            lines.append(f"  key {name}: {want or 'manual'} — {reason}")
    headline = (f"correct {totals['correct']} wrong {totals['wrong']} manual {totals['inspect']} "
                f"incomplete {totals['INCOMPLETE']} | missed blockers {totals['issues-missed']} "
                f"unnecessary blockers {totals['issues-unnecessary']}")
    return '\n'.join([lines[0], headline, *lines[1:]]), changes


def fingerprint(name):
    case = cases[name]
    prefix = 'inputs/' + case['input']
    payload = [case, key[case['input']], load(prefix + '.json'), Path(prefix + '.txt').read_text()]
    return hashlib.sha256(json.dumps(payload, sort_keys=True).encode()).hexdigest()


def matched(runs, held_out):
    """Pair by case and repeat position, never by surviving result order."""
    first = runs[0]
    names = [r['name'] for r in first['rows']]
    digests = {name: fingerprint(name) for name in names}
    if not held_out <= {cases[n]['input'] for n in names}:
        raise ValueError('missing held-out input')
    for run in runs:
        if (run['model'] != first['model'] or run['revision'] != first['revision']
                or run.get('fixtures') != digests or [r['name'] for r in run['rows']] != names):
            raise ValueError('expected identical revision, model, fixtures and case sequence')
    common = [all(score(r)[0] != 'INCOMPLETE' for r in rows)
              for rows in zip(*(run['rows'] for run in runs))]
    for run in runs:
        print(run['arm'], run['revision'], run['model'])
        for subset in ('all', 'matched'):
            stats = collections.defaultdict(collections.Counter)
            for i, row in enumerate(run['rows']):
                if subset == 'matched' and not common[i]:
                    continue
                case = cases[row['name']]
                expected, issues, _ = expectations(case)
                group = ('manual' if expected is None else 'held-out' if case['input'] in held_out
                         else 'familiar')
                counts = stats[group]
                status, scores, _ = score(row)
                if status == 'INCOMPLETE':
                    print(f"  incomplete row {i+1}: {row['name']}")
                    continue
                counts['complete'] += 1
                counts.update(value[1] for value in issues.values())
                counts.update(scores.values())
                review = row['result']['gate']['review']
                counts['raw'] += sum(r['severity'] == 'IMPORTANT' for r in review['rulings'])
                counts['effective'] += sum(f['section'] == 'IMPORTANT' for f in review['findings'])
                counts['tokens'] += (row['result']['usage'] or {}).get('totalTokens', 0)
            for group, s in stats.items():
                print(f"  {subset} {group}: {s['complete']} complete, missed {s['missed']}/{s['BLOCK']}, "
                      f"unnecessary {s['unnecessary']}/{s['PASS']}, IMPORTANT {s['raw']} → {s['effective']}, "
                      f"{s['tokens']} tokens")


def main():
    if sys.argv[1] == 'matched':
        matched([load(path) for path in sys.argv[3:]], set(filter(None, sys.argv[2].split(','))))
        return
    runs = [load(path) for path in sys.argv[2:]]
    summaries = []
    for run in runs:
        digests = {r['name']: fingerprint(r['name']) for r in run['rows']}
        if 'fixtures' in run and run['fixtures'] != digests:
            raise ValueError('fixtures changed; rerun both revisions with the same cases and keys')
        run['fixtures'] = digests
        report, changes = summarize(run)
        summaries.append(changes)
        if sys.argv[1] == 'json':
            print(json.dumps(run))
            return
        print(report)
    print('\nVerdict and issue frequencies (before → after for comparisons)')
    for name in sorted(set().union(*summaries)):
        print(name, ' → '.join(str(dict(s[name])) for s in summaries))


if __name__ == '__main__':
    main()
