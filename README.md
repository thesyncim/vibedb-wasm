# Extension development moved to vibedb-ext

Build linked Go kernels and verified SQL projections in
[vibedb-ext](https://github.com/thesyncim/vibedb-ext). The pricing,
ranking, redaction and event examples now use the same scalar functions,
batch columns and graph readers as VibeDB.

Try graph filtering before vector scoring with Go 1.27 or later.

```sh
go run github.com/thesyncim/vibedb-ext/examples/shortlist@v0.13.0
```

In VibeDB, run `go run ./examples/extensions` to replace a ranking policy
on a prepared statement and query a graph inside a transaction.
