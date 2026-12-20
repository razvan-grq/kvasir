const test = require('node:test')
const assert = require('node:assert/strict')
const text = require('node:fs').readFileSync(__dirname + '/examples/s4-001.jsonl', 'utf8')
const check = require('./validate.cjs')
const rows = text.trim().split('\n').map(line => JSON.parse(line))
const ofType = type => rows.filter(r => r.type === type)
const runs = ofType('run')

test('S4-001 is a single manual baseline across five revisions', () => {
  assert.deepEqual(check(text), {project: 1, task: 1, run: 5, execution: 15,
    finding: 40, adjudication: 49, check: 90, topics: 33})
  assert.equal(ofType('task')[0].study, 'baseline')
  assert.equal(new Set(runs.map(r => r.candidate_id)).size, 5)
  assert.ok(runs.every(r => r.coordination === 'manual' && r.usage.cost_usd === null))
  assert.equal(runs.at(-1).outcome, 'fixture_ready')
})

test('original implementation topics retain reviewer overlap and separate coverage', () => {
  const who = new Map(ofType('execution').map(e => [e.id, e.family]))
  const topics = new Map()
  for (const f of ofType('finding').filter(f => f.run_id === runs[0].id)) {
    if (!topics.has(f.defect_id)) topics.set(f.defect_id, [])
    topics.get(f.defect_id).push(f.category === 'coverage' ? 'audit' : who.get(f.execution_id))
  }
  const tally = {}
  for (const reviewers of topics.values()) {
    const k = reviewers.sort().join('+')
    tally[k] = (tally[k] || 0) + 1
  }
  assert.deepEqual(tally, {codex: 7, claude: 6, 'claude+codex': 5, 'audit+audit': 1})
  const decisions = ofType('adjudication').filter(a => a.run_id === runs[1].id && topics.has(a.defect_id))
  assert.deepEqual(['fixed', 'partial', 'persists'].map(k => decisions.filter(a => a.resolution === k).length), [11,7,1])
})

test('four of six scoped passes became six, within ten acceptance passes', () => {
  const results = i => ofType('check').filter(c => c.run_id === runs[i].id && !c.execution_id)
  const first = results(2)
  const final = results(4)
  assert.equal(first.length, 6)
  assert.equal(first.filter(c => c.result === 'pass').length, 4)
  assert.equal(final.length, 10)
  assert.ok(final.every(c => c.result === 'pass'))
  assert.ok(first.every(c => final.some(d => c.defect_id === d.defect_id)))
})

test('reject extra data, duplicate IDs, broken joins and invalid revisions', () => {
  const bad = obj => assert.throws(() => check(JSON.stringify(obj)))
  bad({...rows[0], path: 'example'})
  bad({...rows[0], contributor_id: 'user-name'})
  bad(runs[0])
  assert.throws(() => check(text + JSON.stringify(rows[0])))
  const mutate = (target, fields) => assert.throws(() =>
    check(rows.map(r => JSON.stringify(r === target ? {...r, ...fields} : r)).join('\n')))
  mutate(runs[0], {usage: {...runs[0].usage, prompt: 'example'}})
  mutate(ofType('adjudication')[0], {revision: 2})
  mutate(ofType('finding')[0], {run_id: runs[1].id})
})
