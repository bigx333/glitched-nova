#!/usr/bin/env python3
"""dbdiff.py BEFORE AFTER: rows of BEFORE that AFTER lacks or has changed."""
import collections, sqlite3, sys
a, b = (sqlite3.connect(f"file:{p}?mode=ro", uri=True) for p in sys.argv[1:3])
def tables(c):
    virt = [r[0] for r in c.execute("select name from sqlite_master where type='table' and sql like 'CREATE VIRTUAL%'")]
    return {r[0] for r in c.execute("select name from sqlite_master where type='table' and name not like 'sqlite_%'")
            if not any(r[0] == v or r[0].startswith(v + "_") for v in virt)}
def cols(c, t): return [(r[1], r[5]) for r in c.execute(f'pragma table_info("{t}")')]
bad = 0
for t in sorted(tables(a)):
    if t not in tables(b):
        n = a.execute(f'select count(*) from "{t}"').fetchone()[0]
        print(f"table {t} is gone ({n} rows)"); bad += n > 0; continue
    ca, cb = cols(a, t), {n for n, _ in cols(b, t)}
    gone = [n for n, _ in ca if n not in cb]
    if gone: print(f"{t}: columns gone {gone}"); bad += 1
    names = [n for n, _ in ca if n in cb]
    pk = [n for n, k in sorted(ca, key=lambda x: x[1]) if k] or names
    sel = f'select {",".join(chr(34)+n+chr(34) for n in names)} from "{t}"'
    def load(c): return {tuple(r[names.index(k)] for k in pk): r for r in c.execute(sel)}
    x, y = load(a), load(b)
    lost = [k for k in x if k not in y]
    diff = collections.Counter(n for k in x if k in y for i, n in enumerate(names) if x[k][i] != y[k][i])
    if lost: print(f"{t}: LOST {len(lost)} of {len(x)}, e.g. {str(lost[0])[:90]}"); bad += 1
    if diff: print(f"{t}: changed {dict(diff)}")
    if len(y) > len(x) - len(lost): print(f"{t}: {len(y) - len(x) + len(lost)} new")
print("integrity:", b.execute("pragma integrity_check").fetchone()[0], " foreign keys:", len(b.execute("pragma foreign_key_check").fetchall()), "broken")
print("migrations:", [r[0] for r in b.execute("select version from schema_migrations where version > 28 order by 1")])
sys.exit(bad > 0)
