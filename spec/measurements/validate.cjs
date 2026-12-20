// Offline check for one self-contained JSONL stream. Requires Ajv 8.
const fs = require('node:fs')
const Ajv = require('ajv/dist/2020')
const schema = require('./trial-v1.schema.json')
const validate = new Ajv({strict: true, ownProperties: true}).compile(schema)

function check(text) {
  const records = new Map(), topics = new Map(), candidates = new Map()
  const versions = new Map(), observations = new Set(), counts = {}
  let line = 0
  function requireValid(condition, message) {
    if (!condition) throw Error('line ' + line + ': ' + message)
  }
  function lookup(id, type) {
    const row = records.get(id)
    requireValid(row?.type === type, 'missing earlier ' + type)
    return row
  }
  for (const raw of text.replace(/\n$/, '').split('\n')) {
    line++
    let row
    try { row = JSON.parse(raw) } catch { throw Error('invalid JSON at line ' + line) }
    if (!validate(row)) {
      const problem = validate.errors.find(e => e.schemaPath.includes('/' + row?.type + '/')) || validate.errors[0]
      throw Error('line ' + line + ': ' + problem.instancePath + ' ' + problem.message)
    }
    const {id, type, run_id, defect_id, execution_id} = row
    requireValid(!records.has(id), 'duplicate record ID')
    if (type === 'task') lookup(row.project_id, 'project')
    if (type === 'run') {
      const task = lookup(row.task_id, 'task')
      const previous = candidates.get(row.candidate_id)
      requireValid(!previous || previous === task.id, 'candidate shared across tasks')
      candidates.set(row.candidate_id, task.id)
      if (task.controlled) requireValid(row.budget !== null, 'controlled run needs budget')
    }
    if (run_id) {
      const run = lookup(run_id, 'run')
      if (execution_id) requireValid(lookup(execution_id, 'execution').run_id === run_id, 'execution belongs to another run')
      if (type === 'finding') {
        requireValid(row.origin !== 'review' || execution_id, 'review needs execution')
        if (!topics.has(defect_id)) topics.set(defect_id, run.task_id)
      }
      if (defect_id) requireValid(topics.get(defect_id) === run.task_id, 'unknown or cross-task defect')
      if (type === 'adjudication') {
        requireValid(row.revision === (versions.get(defect_id) || 0) + 1, 'nonconsecutive revision')
        versions.set(defect_id, row.revision)
      }
      if (type === 'check' || type === 'finding') {
        const key = [type, run_id, execution_id, defect_id, row.origin].join('/')
        requireValid(!observations.has(key), 'duplicate observation')
        observations.add(key)
      }
    }
    records.set(id, row)
    counts[type] = (counts[type] || 0) + 1
  }
  return {...counts, topics: topics.size}
}

if (require.main === module) {
  try {
    if (process.argv.length !== 3) throw Error('expected one JSONL file')
    const bytes = fs.readFileSync(process.argv[2])
    console.log(check(new TextDecoder('utf-8', {fatal: true, ignoreBOM: true}).decode(bytes)))
  } catch (error) {
    console.error(error.message)
    process.exitCode = 1
  }
}
module.exports = check
