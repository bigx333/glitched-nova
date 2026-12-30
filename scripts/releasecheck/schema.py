#!/usr/bin/env python3
"""schema.py NAME=DB...: how the schema of each database differs from the first."""
import re, sqlite3, sys
def load(p):
    c = sqlite3.connect(f"file:{p}?mode=ro", uri=True); out = set()
    for typ, name, tbl, sql in c.execute("select type, name, tbl_name, sql from sqlite_master where name not like 'sqlite_%'"):
        if typ == "table" and not (sql or "").startswith("CREATE VIRTUAL"):
            try: out |= {f"{name}.{r[1]} {r[2]} notnull={r[3]} default={r[4]} pk={r[5]}" for r in c.execute(f'pragma table_info("{name}")')}
            except sqlite3.Error: out.add(name)
        else: out.add(f"{typ} {name}: " + re.sub(r"\s+", " ", sql or ""))
    return out | {f"migration {v} {n}" for v, n in c.execute("select version, name from schema_migrations")}
dbs = [a.split("=", 1) for a in sys.argv[1:]]
first, bad = load(dbs[0][1]), 0
for name, p in dbs[1:]:
    s = load(p); d = [f"  only in {dbs[0][0]}: {x[:150]}" for x in sorted(first - s)] + [f"  only in {name}: {x[:150]}" for x in sorted(s - first)]
    print(("FAIL" if d else "ok  "), f"schema of {name} is that of {dbs[0][0]}", *d, sep="\n" if d else " "); bad += bool(d)
sys.exit(bad > 0)
