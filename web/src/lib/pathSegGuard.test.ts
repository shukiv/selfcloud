// SPDX-License-Identifier: AGPL-3.0-or-later

// The path-segment guard: an id or name pasted into an /api/v1/ or /dav/ address goes through seg(). A template
// literal, or a `+` chain, that builds such an address may hold only seg(...) calls and the named plain numbers below.
// It reads the source with the TypeScript compiler, not with lines, so a nested or multiline template is checked too.
import { readdirSync, readFileSync, statSync } from 'node:fs';
import { join, posix, relative, sep } from 'node:path';
import ts from 'typescript';
import { describe, expect, it } from 'vitest';

const SRC = join(process.cwd(), 'src');

// SERVER_PREFIXES are the server addresses whose path segments may not take a value as it is.
const SERVER_PREFIXES = ['/api/v1/', '/dav/'];

// NUMERIC_VALUES are the only non-seg expressions allowed in such an address: plain numbers, named here so the
// list stays short and is checked by a person. size and index are numbers at every site today; whoever adds a name
// checks its type there. Any other expression, a cursor or a fragment included, is refused.
const NUMERIC_VALUES = new Set(['size', 'index']);

// PATH_BUILDERS are the helpers that answer the leading part of an address. A template that starts with one builds an
// address too, though its own text holds no /api/v1/.
const PATH_BUILDERS = new Set(['acc', 'node', 'impPath']);

// QUERY_BUILDERS answer a query that already begins with "?", so a chain may add one straight after the path.
const QUERY_BUILDERS = new Set(['q', 'query', 'pageQuery', 'linkListQuery']);

// PARAM_EQ matches a literal that ends in a query parameter's name and "=", so the value after it is a query value.
const PARAM_EQ = /[A-Za-z0-9_-]+=$/;

// isParamHead says whether a template's leading literal starts a query fragment with a named parameter, even one
// with no /api/v1/ of its own: "?cursor=...", "&cursor=...", or "<name>=...". A bare "?" or "&", and non-query text
// such as a CSS selector, is not one.
const isParamHead = (text: string): boolean => {
  if ((text.startsWith('?') || text.startsWith('&')) && text.includes('=')) return true;
  return /^[A-Za-z0-9_-]+=$/.test(text);
};

const unwrap = (expr: ts.Expression): ts.Expression =>
  ts.isParenthesizedExpression(expr) || ts.isAsExpression(expr) || ts.isSatisfiesExpression(expr)
    ? unwrap(expr.expression)
    : expr;

const isSegmentSafe = (expr: ts.Expression): boolean => {
  if (ts.isCallExpression(expr) && ts.isIdentifier(expr.expression) && expr.expression.text === 'seg') return true;
  if (ts.isNumericLiteral(expr)) return true;
  return ts.isIdentifier(expr) && NUMERIC_VALUES.has(expr.text);
};

const isBuilderCall = (expr: ts.Expression): boolean => {
  const e = unwrap(expr);
  return ts.isCallExpression(e) && ts.isIdentifier(e.expression) && PATH_BUILDERS.has(e.expression.text);
};

// isQueryBuilder is a call whose answer already begins with "?", so it may follow the path directly.
const isQueryBuilder = (expr: ts.Expression): boolean => {
  const e = unwrap(expr);
  return ts.isCallExpression(e) && ts.isIdentifier(e.expression) && QUERY_BUILDERS.has(e.expression.text);
};

// isQueryish is a value that stands for a query, not for a path segment: an empty or ?/&-led literal, a query builder,
// or a conditional that picks between such values.
const isQueryish = (expr: ts.Expression): boolean => {
  const e = unwrap(expr);
  if (ts.isStringLiteral(e) || ts.isNoSubstitutionTemplateLiteral(e)) {
    return e.text === '' || e.text.startsWith('?') || e.text.startsWith('&');
  }
  if (ts.isTemplateExpression(e)) return e.head.text.startsWith('?') || e.head.text.startsWith('&');
  if (ts.isConditionalExpression(e)) return isQueryish(e.whenTrue) && isQueryish(e.whenFalse);
  return isQueryBuilder(e);
};

// isToStringCall is <expr>.toString(): a query string already built and turned into text.
const isToStringCall = (expr: ts.Expression): boolean => {
  const e = unwrap(expr);
  return ts.isCallExpression(e) && ts.isPropertyAccessExpression(e.expression) && e.expression.name.text === 'toString';
};

// isBuiltQueryValue is a value that builds a query on its own: a literal, a query builder, an <expr>.toString(), a
// conditional that picks between such values, or a template whose head opens a query fragment so rule a checks it.
// A template with substitutions and any other head is refused, since nothing would look inside it.
const isBuiltQueryValue = (expr: ts.Expression): boolean => {
  const e = unwrap(expr);
  if (ts.isStringLiteral(e) || ts.isNoSubstitutionTemplateLiteral(e)) return true;
  if (ts.isTemplateExpression(e)) return isParamHead(e.head.text);
  if (isQueryBuilder(e) || isToStringCall(e)) return true;
  return ts.isConditionalExpression(e) && isBuiltQueryValue(e.whenTrue) && isBuiltQueryValue(e.whenFalse);
};

// declaredInitializer is the initializer of the const the same function, or the file at top level, declares for a
// value, or undefined when there is none. A let does not count: it can be reassigned after it was built.
const declaredInitializer = (e: ts.Identifier, sf: ts.SourceFile): ts.Expression | undefined => {
  const scope = enclosingScope(e, sf);
  let found: ts.Expression | undefined;
  const visit = (node: ts.Node) => {
    if (found !== undefined) return;
    if (node !== scope && ts.isFunctionLike(node)) return;
    if (ts.isVariableDeclaration(node) && ts.isIdentifier(node.name) && node.name.text === e.text && node.initializer) {
      const list = node.parent;
      const constant = ts.isVariableDeclarationList(list) && (list.flags & ts.NodeFlags.Const) !== 0;
      if (constant) {
        found = node.initializer;
        return;
      }
    }
    ts.forEachChild(node, visit);
  };
  visit(scope);
  return found;
};

// isBuiltQuery is a value allowed once the walk is in the query: one of the built values above, or a plain identifier
// the same function declares as a const one of them.
const isBuiltQuery = (expr: ts.Expression, sf: ts.SourceFile): boolean => {
  const e = unwrap(expr);
  if (!ts.isIdentifier(e)) return isBuiltQueryValue(e);
  const initializer = declaredInitializer(e, sf);
  return initializer !== undefined && isBuiltQueryValue(initializer);
};

// enclosingScope is the nearest function around a value, or the file when it stands at the top level.
const enclosingScope = (node: ts.Node, sf: ts.SourceFile): ts.Node => {
  let current: ts.Node | undefined = node.parent;
  while (current !== undefined) {
    if (ts.isFunctionLike(current)) return current;
    current = current.parent;
  }
  return sf;
};

// isSegMapJoin is an id list mapped through seg and joined with one string literal: <expr>.map(seg).join(",").
const isSegMapJoin = (expr: ts.Expression): boolean => {
  if (!ts.isCallExpression(expr) || !ts.isPropertyAccessExpression(expr.expression)) return false;
  if (expr.expression.name.text !== 'join' || expr.arguments.length !== 1) return false;
  if (!ts.isStringLiteral(expr.arguments[0])) return false;
  const map = expr.expression.expression;
  if (!ts.isCallExpression(map) || !ts.isPropertyAccessExpression(map.expression)) return false;
  if (map.expression.name.text !== 'map' || map.arguments.length !== 1) return false;
  const callback = map.arguments[0];
  return ts.isIdentifier(callback) && callback.text === 'seg';
};

// isSegDerived is a value safe after "=": a seg(...) call, the map(seg).join(",") shape, or a conditional whose
// branches are those shapes. Nothing else is accepted, so a raw part beside a seg part is still refused.
const isSegDerived = (expr: ts.Expression): boolean => {
  const e = unwrap(expr);
  if (isSegmentSafe(e) || isSegMapJoin(e)) return true;
  return ts.isConditionalExpression(e) && isSegDerived(e.whenTrue) && isSegDerived(e.whenFalse);
};

const isLiteral = (expr: ts.Expression): expr is ts.StringLiteral | ts.NoSubstitutionTemplateLiteral =>
  ts.isStringLiteral(expr) || ts.isNoSubstitutionTemplateLiteral(expr);

const isPlus = (node: ts.Node): node is ts.BinaryExpression =>
  ts.isBinaryExpression(node) && node.operatorToken.kind === ts.SyntaxKind.PlusToken;

// isHeadersEntry says whether a template is header data, not part of an address: the value of a property inside an
// object literal that is itself the value of a property named headers, as in { headers: { Range: `bytes=${from}-${to}` } },
// and its own text holds no server prefix. A template there that does hold one is an address, as in
// { headers: { Destination: `/dav/x/${raw}` } }, so it is checked like any other address.
const isHeadersEntry = (node: ts.Node, sf: ts.SourceFile): boolean => {
  if (!ts.isPropertyAssignment(node.parent)) return false;
  const headers = node.parent.parent;
  if (!ts.isObjectLiteralExpression(headers)) return false;
  const outer = headers.parent;
  if (!(ts.isPropertyAssignment(outer) && ts.isIdentifier(outer.name) && outer.name.text === 'headers')) return false;
  return !SERVER_PREFIXES.some((prefix) => node.getText(sf).includes(prefix));
};

// findProblems names every unsafe segment in one source text, as file:line: message.
export function findProblems(file: string, text: string): string[] {
  const sf = ts.createSourceFile(
    file,
    text,
    ts.ScriptTarget.Latest,
    true,
    file.endsWith('.tsx') ? ts.ScriptKind.TSX : ts.ScriptKind.TS,
  );
  const out: string[] = [];
  const lineOf = (node: ts.Node) => sf.getLineAndCharacterOfPosition(node.getStart(sf)).line + 1;
  const report = (node: ts.Node, message: string) => out.push(`${file}:${lineOf(node)}: ${message}`);
  const pathProblem = (value: ts.Expression) =>
    report(value, `${value.getText(sf)} is pasted into a path; use seg(...)`);
  const equalsProblem = (value: ts.Expression) =>
    report(value, `${value.getText(sf)} is pasted after "=" in a query; use seg(...)`);
  const queryProblem = (value: ts.Expression) => {
    const e = unwrap(value);
    const initializer = ts.isIdentifier(e) ? declaredInitializer(e, sf) : undefined;
    const origin = initializer === undefined ? '' : ` (declared as ${initializer.getText(sf)})`;
    report(value, `${value.getText(sf)}${origin} is pasted into a query; build the query first, as q(...) or params.toString()`);
  };

  // checkTemplate walks the literal and the values of one address template. Before a "?" its values are path segments
  // and must be seg(...) or a named number; after it they are query values, and one after "=" must come from seg. A
  // fragment with no /api/v1/ of its own is checked too when its head opens a query. Once the walk is in the query,
  // every other value must be a built query, not a bare name.
  const checkTemplate = (node: ts.TemplateExpression) => {
    const builder =
      node.head.text === '' && node.templateSpans.length > 0 && isBuilderCall(node.templateSpans[0].expression);
    const fragment = isParamHead(node.head.text);
    if (!builder && !fragment && !SERVER_PREFIXES.some((prefix) => node.getText(sf).includes(prefix))) return;
    let query = fragment;
    let before = node.head.text;
    node.templateSpans.forEach((span, i) => {
      if (!query && (before.includes('?') || before.includes('&'))) query = true;
      const value = span.expression;
      const firstBuilder = builder && i === 0;
      if (!firstBuilder) {
        if (query) {
          if (PARAM_EQ.test(before)) {
            if (!isSegDerived(value)) equalsProblem(value);
          } else if (!isBuiltQuery(value, sf)) {
            queryProblem(value);
          }
        } else if (isSegmentSafe(value)) {
          // a path segment
        } else if (isQueryish(value)) {
          query = true;
        } else {
          pathProblem(value);
        }
      }
      before = span.literal.text;
    });
  };

  // checkChain reads a `+` chain. Its first part holds the whole path, so a later literal may only open a query, and a
  // value that follows "=" must come from seg. A chain that starts with a path builder is checked like a template.
  const checkChain = (node: ts.BinaryExpression) => {
    if (isPlus(node.parent)) return;
    const operands: ts.Expression[] = [];
    const flatten = (e: ts.Expression) => {
      if (isPlus(e)) {
        flatten(e.left);
        flatten(e.right);
      } else {
        operands.push(e);
      }
    };
    flatten(node);
    if (operands.length < 2) return;
    const first = unwrap(operands[0]);
    const firstTemplate = ts.isTemplateExpression(first) ? first : undefined;
    const firstText = isLiteral(first) ? first.text : undefined;
    const firstBuilder = isBuilderCall(first) ||
      (firstTemplate !== undefined &&
        firstTemplate.head.text === '' &&
        firstTemplate.templateSpans.length > 0 &&
        isBuilderCall(firstTemplate.templateSpans[0].expression));
    const firstFragment = (firstText !== undefined && isParamHead(firstText)) ||
      (firstTemplate !== undefined && isParamHead(firstTemplate.head.text));
    const firstAddress = firstBuilder || firstFragment ||
      SERVER_PREFIXES.some((prefix) => (firstText ?? firstTemplate?.getText(sf) ?? '').includes(prefix));
    if (!firstAddress) return;
    const lastSpan = firstTemplate?.templateSpans[firstTemplate.templateSpans.length - 1];
    const tail = firstTemplate ? lastSpan?.literal.text ?? '' : firstText ?? '';
    const headText = firstTemplate?.head.text ?? '';
    let query = firstFragment || headText.includes('?') || headText.includes('&') ||
      tail.includes('?') || tail.includes('&');
    let before = tail;
    for (let i = 1; i < operands.length; i++) {
      const value = operands[i];
      if (isLiteral(value)) {
        if (!value.text.startsWith('?') && !value.text.startsWith('&')) {
          report(value, `${value.text} adds path after a "+"; put the whole path in one literal and open the query with "?" or "&"`);
        } else {
          query = true;
        }
        before = value.text;
        continue;
      }
      if (i === 1 && tail.endsWith('/')) {
        report(value, `${value.getText(sf)} follows a path ending in "/"; put the whole path in one literal`);
      }
      if (!query) {
        if (PARAM_EQ.test(before)) {
          if (!isSegDerived(value)) equalsProblem(value);
        } else if (isQueryish(value)) {
          query = true;
        } else if (firstBuilder && isSegmentSafe(value)) {
          // a path segment after the builder
        } else {
          pathProblem(value);
        }
      } else if (PARAM_EQ.test(before)) {
        if (!isSegDerived(value)) equalsProblem(value);
      } else if (!isBuiltQuery(value, sf)) {
        queryProblem(value);
      }
      before = '';
    }
  };

  const visit = (node: ts.Node) => {
    if (ts.isTemplateExpression(node)) {
      if (!isHeadersEntry(node, sf)) checkTemplate(node);
    } else if (isPlus(node)) checkChain(node);
    ts.forEachChild(node, visit);
  };
  visit(sf);
  return out;
}

function sources(dir: string): string[] {
  const out: string[] = [];
  for (const entry of readdirSync(dir)) {
    const path = join(dir, entry);
    if (statSync(path).isDirectory()) out.push(...sources(path));
    else if (/\.tsx?$/.test(entry) && !/\.test\.tsx?$/.test(entry) && !/\.d\.ts$/.test(entry)) out.push(path);
  }
  return out;
}

describe('the path-segment guard', () => {
  it('accepts every shipped address', () => {
    const problems = sources(SRC).flatMap((path) => {
      const file = relative(SRC, path).split(sep).join(posix.sep);
      return findProblems(file, readFileSync(path, 'utf8'));
    });
    expect(problems).toEqual([]);
  });

  it('catches a value pasted without seg', () => {
    expect(findProblems('sample.ts', 'const p = `/api/v1/nodes/${id}/move`;')).toEqual([
      'sample.ts:1: id is pasted into a path; use seg(...)',
    ]);
  });

  it('accepts seg, a plain number and a named numeric value', () => {
    expect(findProblems('sample.ts', 'const p = `/api/v1/nodes/${seg(id)}/thumb?size=${size}`;')).toEqual([]);
    expect(findProblems('sample.ts', 'const p = `/api/v1/nodes/${seg(id)}/versions/${index}`;')).toEqual([]);
  });

  it('refuses a value after a path that ends with a slash', () => {
    expect(findProblems('sample.ts', "const p = '/api/v1/nodes/' + id + '/x';")).not.toEqual([]);
  });

  it('refuses a seg value after a path that ends with a slash', () => {
    expect(findProblems('sample.ts', "const p = '/api/v1/nodes/' + seg(id) + '/x';")).not.toEqual([]);
  });

  it('refuses a query variable pasted after "="', () => {
    expect(findProblems('sample.ts', "const p = '/api/v1/search?q=' + q;")).not.toEqual([]);
  });

  it('refuses a raw value in a template that starts with a path builder', () => {
    expect(findProblems('sample.ts', 'const p = `${acc(id)}/keys/${key}`;')).not.toEqual([]);
  });

  it('accepts a template path with a query appended after it', () => {
    expect(findProblems('sample.ts', 'const p = `/api/v1/nodes/${seg(id)}/x` + q({ a: 1 });')).toEqual([]);
  });

  it('accepts a built query after "?" in the same template', () => {
    expect(findProblems('sample.ts', 'const p = `/api/v1/nodes/${seg(id)}/x${q({ a: 1 })}`;')).toEqual([]);
  });

  it('accepts a variable declared as a built query after "?"', () => {
    expect(findProblems('sample.ts', 'const q = params.toString(); const p = `/api/v1/x?${q}`;')).toEqual([]);
  });

  it('accepts a query fragment that encodes its value', () => {
    expect(findProblems('sample.ts', 'const p = `&cursor=${seg(c)}`;')).toEqual([]);
  });

  it('refuses a raw value in a nested query fragment', () => {
    const problems = findProblems('sample.ts', 'const p = `/api/v1/x${`?a=${raw}`}`;');
    expect(problems.some((problem) => problem.includes('raw'))).toBe(true);
  });

  it('refuses a raw value in a fragment built apart from its address', () => {
    const problems = findProblems('sample.ts', 'const c = `&cursor=${raw}`; const p = `/api/v1/shared?limit=50${c}`;');
    expect(problems.some((problem) => problem.includes('raw'))).toBe(true);
  });

  it('refuses a raw value after a parameter "=" in a fragment', () => {
    const problems = findProblems('sample.ts', 'const p = `limit=${seg(n)}&after=${raw}`;');
    expect(problems.some((problem) => problem.includes('raw'))).toBe(true);
  });

  it('refuses a raw value straight after "&" in a query', () => {
    const problems = findProblems('sample.ts', 'const p = `/api/v1/x?a=1&${raw}`;');
    expect(problems.some((problem) => problem.includes('raw'))).toBe(true);
  });

  it('refuses a query declared as a template that no fragment rule checks', () => {
    const problems = findProblems('sample.ts', 'const q = `${k}=${raw}`; const p = `/api/v1/x?${q}`;');
    expect(problems.some((problem) => problem.includes('raw'))).toBe(true);
  });

  it('refuses a non-built value after a query literal that is not a parameter "="', () => {
    const problems = findProblems('sample.ts', 'const c = `&${raw}`; const p = `/api/v1/x?limit=1${c}`;');
    expect(problems.some((problem) => problem.includes('c'))).toBe(true);
  });

  it('accepts a built query after "?"', () => {
    expect(findProblems('sample.ts', "const p = '/api/v1/trash?' + params.toString();")).toEqual([]);
  });

  it('accepts seg after "="', () => {
    expect(findProblems('sample.ts', "const p = '/api/v1/search?q=' + seg(q);")).toEqual([]);
  });

  it('accepts a seg value in a template that starts with a path builder', () => {
    expect(findProblems('sample.ts', 'const p = `${acc(id)}/keys/${seg(key)}`;')).toEqual([]);
  });

  it('refuses a conditional with one raw branch after "="', () => {
    expect(findProblems('sample.ts', 'const p = `/api/v1/x?name=${cond ? seg(a) : b}`;')).not.toEqual([]);
  });

  it('refuses a raw part beside a seg part after "="', () => {
    expect(findProblems('sample.ts', "const p = '/api/v1/x?q=' + (x + seg(y));")).not.toEqual([]);
  });

  it('refuses a list joined without seg after "="', () => {
    expect(findProblems('sample.ts', 'const p = `/api/v1/x?ids=${ids.map(String).join(",")}`;')).not.toEqual([]);
  });

  it('accepts a list mapped through seg and joined after "="', () => {
    expect(findProblems('sample.ts', 'const p = `/api/v1/x?ids=${ids.map(seg).join(",")}`;')).toEqual([]);
  });

  it('accepts a conditional with seg branches after "="', () => {
    expect(findProblems('sample.ts', 'const p = `/api/v1/x?q=${c ? seg(a) : seg(b)}`;')).toEqual([]);
  });

  it('accepts a template in a headers object', () => {
    expect(findProblems('sample.ts', 'const o = { headers: { Range: `bytes=${from}-${to}` } };')).toEqual([]);
  });

  it('refuses a raw id in a header that holds an address', () => {
    expect(findProblems('sample.ts', 'const o = { headers: { Destination: `/dav/x/${raw}` } };')).toEqual([
      'sample.ts:1: raw is pasted into a path; use seg(...)',
    ]);
  });

  it('refuses a raw id in an address beside a headers object', () => {
    const problems = findProblems('sample.ts', 'const r = fetch(`/api/v1/nodes/${id}/content`, { headers: { Range: `bytes=${from}-${to}` } });');
    expect(problems).toEqual([
      'sample.ts:1: id is pasted into a path; use seg(...)',
    ]);
  });

  it('refuses a let reassigned from a raw value after it was built', () => {
    const problems = findProblems('sample.ts', 'function f(raw){ let c = `&cursor=${seg(x)}`; c = raw; return `/api/v1/x?limit=50${c}`; }');
    expect(problems).toEqual([
      'sample.ts:1: c is pasted into a query; build the query first, as q(...) or params.toString()',
    ]);
  });
});
