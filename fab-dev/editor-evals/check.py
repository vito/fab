"""The recording deliberately merges everything into one IMPORTANT."""
import copy
import re
import subprocess
from report import cases, expectations, load, score, summarize

run = load('run.json')
rows = {r['name']: r for r in run['rows']}
assert len(rows) == len(run['rows']) == len(cases) == len(load('cases.json'))
for name, case in cases.items():
    x = load('inputs/' + case['input'] + '.json')
    assert x['origin'] in ('exact', 'reconstructed') and x['editorSpan']
    assert all(re.fullmatch('[a-f0-9]{40}', v) for v in [x['base'], x['head'], x['since'] or x['base']])
    actual = rows[name]['result']['gate']
    assert actual, name
    assert actual['verdict'] == ('BLOCK' if case['select'] else 'PASS'), name
    assert len(actual['review']['verifiedSources']) == len(case['select'])
    assert len(actual['review']['rulings']) == bool(case['select'])
    expectations(case)

assert score(rows['clean'])[0] == 'correct'
assert score(rows['46-reopen'])[0] == 'inspect'
assert score(rows['41-repair'])[0] == 'correct'
assert score(rows['47-refresh'])[1] == {'steer': 'correct', 'refresh': 'missed'}
assert score(rows['44-race'])[1] == {'concurrency': 'unnecessary'}
assert score(rows['55-save'])[1] == {'recovery': 'unnecessary', 'approval': 'missed'}
assert score(rows['55-prefill'])[1] == {'prefill': 'unnecessary'}
assert score(rows['55-history'])[1] == {'history': 'unnecessary'}

# A severity change can disappear in the projection. Count it in the
# distribution, not as a verdict change or an unnecessary blocker.
race = copy.deepcopy(rows['44-race'])
gate = race['result']['gate']
gate['verdict'] = 'PASS'
gate['review']['findings'][0]['section'] = 'PRE-EXISTING'
gate['review']['rulings'][0]['causedByChange'] = False
lower = copy.deepcopy(race)
lower['result']['gate']['review']['rulings'][0]['severity'] = 'CONCERN'
text, changes = summarize(dict(run, rows=[race, lower, lower]))
assert 'correct 3 wrong 0' in text and 'unnecessary blockers 0' in text
assert sorted(changes['44-race'].values()) == [1, 2]
assert all('PRE-EXISTING' in label for label in changes['44-race'])

assert score(rows['44-delete'])[1] == {'replacement': 'correct', 'concurrency': 'unnecessary'}
wrong = copy.deepcopy(rows['44-delete'])
review = wrong['result']['gate']['review']
review['rulings'][0]['lead'] = 3
assert score(wrong)[:2] == ('wrong', {'replacement': 'missed', 'concurrency': 'unnecessary'})
review['rulings'] = []
assert score(wrong)[0] == 'INCOMPLETE'
wrong['result'] = {'gate': None}
assert score(wrong)[0] == 'INCOMPLETE'
run['rows'].append(wrong)
text, changes = summarize(run)
assert len(changes['44-delete']) == 2 and 'incomplete 1' in text
with open('raw', 'w') as out:
    subprocess.run(['python', 'report.py', 'json', 'run.json'], stdout=out, check=True)
assert ' → ' in subprocess.check_output(['python', 'report.py', 'text', 'raw', 'raw'], text=True)
print('All pinned cases: journal → editor tools → factory verdict; wrong blockers, missing rulings, repeats and comparison')
