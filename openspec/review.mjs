import { createHash } from 'node:crypto';
import { spawnSync } from 'node:child_process';
import { existsSync, readdirSync, readFileSync, writeFileSync } from 'node:fs';
import { join, relative, sep } from 'node:path';
import { fileURLToPath } from 'node:url';

const changes = fileURLToPath(new URL('./changes/', import.meta.url));
const archive = join(changes, 'archive');
const read = (path) => readFileSync(path, 'utf8');
const hash = (bytes) => createHash('sha256').update(bytes).digest('hex');
const nonempty = (value) => typeof value === 'string' && value.trim() !== '';
const digest = (value) => typeof value === 'string' && /^[a-f0-9]{64}$/.test(value);
const engines = new Set(['SQL Server']);

function requireThat(condition, message) {
  if (!condition) throw new Error(message);
}

function * markdown(dir) {
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const path = join(dir, entry.name);
    requireThat(!entry.isSymbolicLink(), `Linked spec path is not supported: ${path}`);
    if (entry.isDirectory()) yield* markdown(path);
    else if (entry.isFile() && entry.name.endsWith('.md')) yield path;
  }
}

function reviews(dir) {
  const path = join(dir, 'reviews.json');
  requireThat(existsSync(path), 'Missing reviews.json');
  return JSON.parse(read(path));
}

function clean(receipt) {
  return receipt?.outcome === 'no-findings' && nonempty(receipt.summary);
}

function reviewedSpecs(dir, evidence) {
  const root = join(dir, 'specs');
  const paths = existsSync(root) ? [...markdown(root)].sort() : [];
  const meta = join(dir, '.openspec.yaml');
  const skip = existsSync(meta) && /^skip_specs:[ \t]+true[ \t]*(?:#.*)?\r?$/m.test(read(meta));
  requireThat(skip === (paths.length === 0), 'Provide spec deltas or explicitly set skip_specs: true for a change with no spec-level impact');
  const snapshot = paths.map((path) => {
    const key = relative(dir, path).split(sep).join('/');
    const sha256 = hash(readFileSync(path));
    const receipt = evidence?.specs?.[key];
    requireThat(clean(receipt) && receipt.sha256 === sha256, `Missing or stale spec review: ${key}`);
    return [key, sha256];
  });
  return hash(JSON.stringify(snapshot));
}

function taskPlan(dir) {
  const path = join(dir, 'tasks.md');
  const lines = read(path).split('\n');
  const tasks = new Map();
  for (const [index, line] of lines.entries()) {
    const box = /^\s*(?:[-*+]|\d{1,9}[.)])\s*\[([^\]\r\n]*)\](?![([])\s*(.*)/.exec(line);
    if (!box) continue;
    const description = box[2].trim();
    const id = /^(\d+(?:\.\d+)+)\s+\S/.exec(description)?.[1];
    requireThat(id && !tasks.has(id), `Missing or duplicate numeric task ID at tasks.md:${index + 1}`);
    requireThat(!lines[index + 1] || /^\s*(?:$|#{1,6}\s|(?:[-*+]|\d{1,9}[.)])\s)/.test(lines[index + 1]),
      `Keep task ${id} and its verification on one line`);
    tasks.set(id, { index, description, done: /^x$/i.test(box[1].trim()) });
  }
  return { path, lines, tasks };
}

function reviewedTask(id, task, evidence, specsSha256) {
  const receipt = evidence?.tasks?.[id];
  requireThat(clean(receipt) && receipt.task === task.description && receipt.specsSha256 === specsSha256 && digest(receipt.diffSha256),
    `Missing or stale task review: ${id}`);
  requireThat(Array.isArray(receipt.checks) && receipt.checks.length > 0 && receipt.checks.every((check) =>
    nonempty(check?.command) && nonempty(check.result) && check.exitCode === 0 &&
    Array.isArray(check.engines) && check.engines.every((engine) => engines.has(engine))),
  `Missing passing verification for task ${id}`);
}

function check(dir, archiving) {
  const { tasks } = taskPlan(dir);
  if (archiving) {
    for (const artifact of ['proposal.md', 'design.md']) {
      requireThat(existsSync(join(dir, artifact)), `Missing ${artifact}`);
    }
    requireThat(tasks.size > 0, 'No tracked tasks in tasks.md');
  }
  const toCheck = [...tasks].filter(([, task]) => archiving || task.done);
  if (!toCheck.length) return;
  const evidence = reviews(dir);
  const specsSha256 = reviewedSpecs(dir, evidence);
  for (const [id, task] of toCheck) {
    requireThat(task.done, `Unfinished task: ${id}`);
    reviewedTask(id, task, evidence, specsSha256);
  }
}

function runOpenSpec(...args) {
  const result = spawnSync('openspec', args, { cwd: fileURLToPath(new URL('../', import.meta.url)), stdio: 'inherit' });
  if (result.error) throw result.error;
  requireThat(result.status === 0, `openspec ${args[0]} failed (${result.signal ?? result.status})`);
}

const [command, name, id, ...extra] = process.argv.slice(2);
let target = name ?? '';
try {
  if (command === 'audit' && !name) {
    for (const root of [changes, archive]) {
      for (const entry of readdirSync(root, { withFileTypes: true })) {
        if (entry.name === 'archive' || !entry.isDirectory()) continue;
        const dir = join(root, entry.name);
        target = entry.name;
        if (root === archive || existsSync(join(dir, 'tasks.md'))) check(dir, root === archive);
      }
    }
    console.log('OpenSpec review evidence passed');
  } else {
    requireThat(['specs', 'complete', 'archive'].includes(command) && /^[a-z0-9]+(?:-[a-z0-9]+)*$/.test(name ?? '') &&
      name !== 'archive' && (command === 'complete' ? id && !extra.length : !id),
    'Usage: node openspec/review.mjs specs <change> | complete <change> <task-id> | archive <change> | audit');
    const dir = join(changes, name);
    if (command === 'archive') {
      check(dir, true);
      runOpenSpec('validate', name, '--type', 'change', '--strict');
      runOpenSpec('archive', name, '--yes');
    } else if (command === 'specs') {
      const evidence = existsSync(join(dir, 'reviews.json')) ? reviews(dir) : undefined;
      console.log(reviewedSpecs(dir, evidence));
    } else {
      const plan = taskPlan(dir);
      const task = plan.tasks.get(id);
      requireThat(task, `Unknown task: ${id}`);
      const evidence = reviews(dir);
      reviewedTask(id, task, evidence, reviewedSpecs(dir, evidence));
      const line = plan.lines[task.index];
      plan.lines[task.index] = `${line.slice(0, line.indexOf('[') + 1)}x${line.slice(line.indexOf(']'))}`;
      writeFileSync(plan.path, plan.lines.join('\n'));
      console.log(`Completed reviewed task ${id}`);
    }
  }
} catch (error) {
  console.error(`OpenSpec review${target ? ` (${target})` : ''}: ${error.message}`);
  process.exitCode = 1;
}
