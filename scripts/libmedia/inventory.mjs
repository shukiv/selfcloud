// SPDX-License-Identifier: AGPL-3.0-or-later

// Lists the third-party npm packages a webpack build put into its output, from the build's stats JSON, so their
// notices can be shipped. Usage: node inventory.mjs LABEL STATS.json
//
// It prints one line per package: "bundled NAME@VERSION LICENSE (LABEL)". It fails when the stats hold no modules,
// when libmedia's own code (@libmedia/*) came from npm instead of the pinned source trees, or when a package's licence
// is missing or not on the allow list below.
import { readFileSync } from 'node:fs'
import { join, sep } from 'node:path'

const [label, statsPath] = process.argv.slice(2)
if (!label || !statsPath) {
  console.error('usage: node inventory.mjs LABEL STATS.json')
  process.exit(2)
}

const ALLOWED = /^(MIT|ISC|BSD-2-Clause|BSD-3-Clause|Apache-2\.0|0BSD|LGPL-.+|GPL-3\.0.*)$/

// One allowed identifier, or an OR expression with at least one; AND, WITH and nesting are refused.
function licenceAllowed(licence) {
  if (typeof licence !== 'string' || licence.trim() === '') return false
  const expr = licence.trim().replace(/^\((.*)\)$/, '$1')
  if (/\sAND\s|\sWITH\s|[()]/i.test(expr)) return false
  return expr.split(/\s+OR\s+/i).some((id) => ALLOWED.test(id.trim()))
}

// The folder of the npm package a module file belongs to, or null if the file is not under node_modules.
function packageRoot(file) {
  const marker = `${sep}node_modules${sep}`
  const at = file.lastIndexOf(marker)
  if (at < 0) return null
  const rest = file.slice(at + marker.length).split(sep)
  const parts = rest[0].startsWith('@') ? rest.slice(0, 2) : rest.slice(0, 1)
  return join(file.slice(0, at + marker.length), ...parts)
}

// A module identifier is "loader!loader?options!/abs/file.ts|suffix"; the last part is the file it was built from.
function resource(identifier) {
  return identifier.split('!').pop().split('|')[0].split('?')[0]
}

function* modules(stats) {
  for (const m of stats.modules || []) {
    yield m
    yield* modules(m)
  }
  for (const child of stats.children || []) yield* modules(child)
}

const stats = JSON.parse(readFileSync(statsPath, 'utf8'))
const found = new Map()
let count = 0
for (const m of modules(stats)) {
  if (typeof m.identifier !== 'string') continue
  count++
  const file = resource(m.identifier)
  const root = file.startsWith(sep) ? packageRoot(file) : null
  if (root) found.set(root, file)
}
if (count === 0) {
  console.error(`INVENTORY FAILED (${label}): the stats list no modules`)
  process.exit(1)
}

const failures = []
const lines = new Set()
for (const [root, file] of found) {
  let pkg
  try {
    pkg = JSON.parse(readFileSync(join(root, 'package.json'), 'utf8'))
  } catch (err) {
    failures.push(`${file}: no readable package.json at ${root} (${err.message})`)
    continue
  }
  const id = `${pkg.name}@${pkg.version}`
  if (String(pkg.name).startsWith('@libmedia/')) {
    failures.push(`${id} came from npm (${file}); libmedia code must come from the pinned source trees`)
  } else if (!licenceAllowed(pkg.license)) {
    failures.push(`${id} has licence ${JSON.stringify(pkg.license ?? pkg.licenses ?? null)}, not on the allow list`)
  } else {
    lines.add(`bundled ${id} ${pkg.license} (${label})`)
  }
}
for (const line of [...lines].sort()) console.log(line)
for (const f of failures) console.error(`INVENTORY FAILED (${label}): ${f}`)
process.exit(failures.length > 0 ? 1 : 0)
