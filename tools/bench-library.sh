#!/bin/sh
# Runs the large-library benchmarks (server/benchlib_bench_test.go) at each
# size given and prints one table, sizes side by side, in milliseconds.
#
#   tools/bench-library.sh                 # 10000 and 100000 books
#   tools/bench-library.sh 50000           # one size
#   BENCH='Lib(EditorSave|RefreshPagesFor)' tools/bench-library.sh 100000
#
# Environment:
#   BENCH       benchmark pattern after "Benchmark" (default: Lib, all of them)
#   BENCHTIME   go test -benchtime (default 5x)
#   CF_BENCH_DIR     where the generated libraries are kept
#                    (default: the user cache dir, calibrefast-bench/)
#   CF_BENCH_COVERS  0: generate libraries without cover.jpg files
#
# The first run at a size generates its library (about a minute at 100k
# books) and keeps it; later runs start at once. Raw `go test` output is
# kept in $OUT (default: a temporary directory) for benchstat.
set -eu
cd "$(dirname "$0")/.."
[ $# -gt 0 ] || set -- 10000 100000
OUT=${OUT:-$(mktemp -d "${TMPDIR:-/tmp}/calibrefast-bench.XXXXXX")}
for n in "$@"; do
	echo "== $n books" >&2
	CF_BENCH_BOOKS=$n go test -tags sqlite_fts5 ./server -run '^$' \
		-bench "^Benchmark${BENCH:-Lib}" -benchtime "${BENCHTIME:-5x}" -timeout 120m \
		2>"$OUT/$n.log" | tee "$OUT/$n.txt" | grep '^Benchmark' >&2 || {
		echo "go test failed; see $OUT/$n.log and $OUT/$n.txt" >&2
		exit 1
	}
done
echo "raw output: $OUT" >&2
echo
# One row per benchmark, one column per size: ms/op, and thumbs/s where
# reported.
for n in "$@"; do
	awk -v n="$n" '/^Benchmark/ {
		name = $1; sub(/^BenchmarkLib/, "", name); sub(/-[0-9]+$/, "", name)
		v = sprintf("%.1f ms", $3 / 1e6)
		for (i = 4; i <= NF; i++) if ($(i+1) == "thumbs/s") v = v sprintf(" (%.0f/s)", $i)
		print n "\t" name "\t" v
	}' "$OUT/$n.txt"
done | awk -F '\t' -v sizes="$*" '
	BEGIN { k = split(sizes, s, " ") }
	{ if (!($2 in seen)) { seen[$2] = 1; order[++rows] = $2 } val[$2, $1] = $3 }
	END {
		printf "| Benchmark |"; for (i = 1; i <= k; i++) printf " %s books |", s[i]; print ""
		printf "|---|"; for (i = 1; i <= k; i++) printf "---:|"; print ""
		for (r = 1; r <= rows; r++) {
			printf "| %s |", order[r]
			for (i = 1; i <= k; i++) printf " %s |", ((order[r], s[i]) in val ? val[order[r], s[i]] : "")
			print ""
		}
	}'
