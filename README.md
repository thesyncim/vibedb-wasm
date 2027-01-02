# Extension development moved to vibedb-ext

Build linked Go kernels and verified SQL projections in
[vibedb-ext](https://github.com/thesyncim/vibedb-ext). The pricing,
ranking, redaction and event examples now use the same scalar functions,
batch columns and graph readers as VibeDB.

Run `go run ./examples/shortlist` in vibedb-ext to filter candidates before
vector scoring. Run `go run ./examples/extensions` in VibeDB to replace a
ranking policy on a prepared statement and query a graph inside a transaction.
