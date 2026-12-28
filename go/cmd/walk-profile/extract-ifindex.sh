#!/bin/sh
# Copyright The nl6 Authors
# SPDX-License-Identifier: Apache-2.0

# extract-ifindex.sh [MIBDIRS] prints ifindex_columns.tsv on stdout, and the
# columns that need a human decision on stderr. MIBDIRS is a colon-separated
# list of directories, given to snmptranslate -M.
#
# It fails rather than print an incomplete extract: walk-profile drops every
# row the extract does not know, so a table missed here is a table missing from
# the rendered profile. A pipeline and a command substitution inside a here-document
# hide the failure of a command, so neither is used where that could shorten the
# output: each step writes a file or sets a variable, and set -e sees its status.

set -eu
LC_ALL=C
export LC_ALL

if [ $# -gt 1 ]; then
	echo "usage: extract-ifindex.sh [MIBDIRS]" >&2
	exit 2
fi
mibdirs=${1:-/usr/share/snmp/mibs}

# Where two MIBs define one OID, the first in this list names it and gives its
# INDEX clause. RFC1213-MIB is last because the newer MIBs replace most of it.
mibs='IF-MIB IP-MIB IP-FORWARD-MIB EtherLike-MIB BRIDGE-MIB IF-INVERTED-STACK-MIB
ENTITY-MIB HOST-RESOURCES-MIB SNMPv2-MIB TCP-MIB UDP-MIB OSPF-MIB BGP4-MIB RFC1213-MIB'

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
trap 'exit 1' HUP INT TERM

die() {
	echo "extract-ifindex.sh: $1" >&2
	exit 1
}
# Counts are compared as strings, so that an empty one is a difference and not an
# error that a condition swallows.
lines() { awk 'END { print NR }' "$1"; }

# The decision for every column that has no InterfaceIndex convention and whose
# DESCRIPTION says ifIndex, in any case: yes (it holds one) or no, and why.
# A column without a decision here, or a decision without its column, is an error.
cat >"$tmp/decisions" <<'DECISIONS'
yes|ipAdEntIfIndex|the interface of the address, identified by the same value of ifIndex
yes|ipNetToMediaIfIndex|the interface of the entry, identified by the same value of ifIndex
yes|ipForwardIfIndex|the ifIndex of the local interface towards the next hop
yes|ipCidrRouteIfIndex|the ifIndex of the local interface towards the next hop
yes|ipRouteIfIndex|the local interface towards the next hop, identified by the same value of ifIndex
yes|atIfIndex|the interface of the entry, identified by the same value of ifIndex
no|ifAlias|a text set by the operator, which has to survive a change of ifIndex
no|ipAddressRowStatus|a RowStatus, whose text names ipAddressIfIndex as the column to set first
no|dot1dBasePortCircuit|an OBJECT IDENTIFIER that tells apart ports sharing one dot1dBasePortIfIndex
no|entAliasLogicalIndexOrZero|an entLogicalIndex or 0, whose text uses ifIndex in an example only
no|entAliasMappingIdentifier|a RowPointer, which can point at an ifEntry row but is an OBJECT IDENTIFIER and not an ifIndex
DECISIONS

# One line per object of a MIB and of what it imports, from snmptranslate -Td:
# mib, oid, name, 1 if this MIB defines it, textual convention, syntax, access,
# INDEX or AUGMENTS, the names in that clause, 1 if the DESCRIPTION says ifIndex.
# An absent field is "-".
cat >"$tmp/facts.awk" <<'AWK'
function reset() {
	name = from = tc = syntax = access = how = clause = last = ""
	says = indesc = 0
}
function dash(s) {
	gsub(/[ \t]+/, " ", s); sub(/^ /, "", s); sub(/ $/, "", s)
	return s == "" ? "-" : s
}
function oidof(s,    n, i, p, o) {
	sub(/^::= \{ */, "", s); sub(/ *\}.*$/, "", s)
	n = split(s, p, " ")
	for (i = 1; i <= n; i++) {
		sub(/^.*\(/, "", p[i]); sub(/\)$/, "", p[i])
		o = o "." p[i]
	}
	return o
}
BEGIN { reset(); OFS = "\t" }
/^::= \{/ {
	own = index("," from ",", "," mib ",") > 0
	print mib, oidof($0), name, own, dash(tc), dash(syntax), dash(access), dash(how), dash(clause), says
	reset(); next
}
indesc { if (tolower($0) ~ /ifindex/) says = 1; next }
/^  DESCRIPTION/ { indesc = 1; if (tolower($0) ~ /ifindex/) says = 1; next }
/^[^ \t]/ { if (index($1, "::") == 0) name = $1; next }
$1 == "--" && $2 == "TEXTUAL" { tc = $4; last = "tc"; next }
$1 == "--" { s = $0; sub(/^  --[ \t]*(FROM)?/, "", s); gsub(/[ \t]/, "", s); from = from s; last = "from"; next }
$1 == "SYNTAX" { syntax = $0; sub(/^ *SYNTAX/, "", syntax); last = "syntax"; next }
$1 == "MAX-ACCESS" { access = $2; last = "access"; next }
$1 == "INDEX" || $1 == "AUGMENTS" { how = $1; clause = $0; sub(/^ *[A-Z]+[ \t]*/, "", clause); gsub(/[{}]/, "", clause); last = "clause"; next }
/^  [A-Z]/ { last = ""; next }
last == "syntax" { syntax = syntax " " $0; next }
last == "clause" { s = $0; gsub(/[{}]/, "", s); clause = clause " " s; next }
AWK

for mib in $mibs; do
	snmptranslate -M "$mibdirs" -m "$mib" -Tz >"$tmp/tz" 2>"$tmp/err"
	oids=$(awk '{ gsub(/"/, "", $2) } $2 ~ /^1\.3\.6\.1\.2\.1\./ { print "." $2 }' "$tmp/tz")
	# Unquoted on purpose: one argument per OID.
	# shellcheck disable=SC2086
	set -- $oids
	want=$#
	: >"$tmp/td"
	if [ "$want" -gt 0 ]; then
		snmptranslate -M "$mibdirs" -m "$mib" -Td "$@" >"$tmp/td" 2>>"$tmp/err"
	fi
	# snmptranslate exits 0 when a module is missing or does not parse to its end.
	# grep exits 1 when it finds nothing, and above 1 when it could not look.
	found=0
	grep -Ei 'cannot|at line|undefined|unlinked|did not find' "$tmp/err" >&2 || found=$?
	[ "$found" -ne 0 ] || die "$mib does not load cleanly"
	[ "$found" -eq 1 ] || die "$mib: could not search the messages of snmptranslate"
	awk -v mib="$mib" -f "$tmp/facts.awk" "$tmp/td" >"$tmp/one"
	got=$(lines "$tmp/one")
	[ "$got" = "$want" ] || die "$mib: read $got objects out of $want"
	awk -F '\t' '$4 == 1 { n++ } END { exit n == 0 }' "$tmp/one" || die "$mib yields no object"
	cat "$tmp/one" >>"$tmp/facts"
done

# Merges the MIBs and writes the rows, each behind a sort key.
cat >"$tmp/rows.awk" <<'AWK'
function fail(msg) { print "extract-ifindex.sh: " msg | "cat >&2"; bad = 1 }
function parent(o) { sub(/\.[0-9]+$/, "", o); return o }
function key(rank, o,    n, i, p, k) {
	n = split(substr(o, 2), p, ".")
	for (i = 1; i <= n; i++) k = k sprintf("%010d.", p[i])
	return rank k
}
function kind(k,    s) {
	s = syn[k]
	if (s ~ /^OCTET STRING \([0-9]+\)$/) { gsub(/[^0-9]/, "", s); return "fixed" s }
	if (tc[k] == "InetAddress") return "inetaddr"
	if (s ~ /^OCTET STRING/) return "octets"
	if (s ~ /^(INTEGER|Integer32|Unsigned32)( |\{|$)/) return "int"
	if (s == "IpAddress") return "ipaddr"
	if (s == "NetworkAddress") return "netaddr"
	if (s == "OBJECT IDENTIFIER") return "oid"
	return ""
}
function parts(m, entry,    k, n, i, p, implied, kd, out, hops) {
	k = m SUBSEP entry
	while (how[k] == "AUGMENTS" && hops++ < 8) k = m SUBSEP clause[k]
	if (how[k] != "INDEX") { fail(m "::" entry ": no INDEX clause at the end of its AUGMENTS"); return "" }
	n = split(clause[k], p, / *, */)
	for (i = 1; i <= n; i++) {
		implied = sub(/^IMPLIED /, "", p[i])
		k = m SUBSEP p[i]
		if (!(k in oid)) { fail(m "::" entry ": index object " p[i] " is unknown"); continue }
		kd = kind(k)
		if (kd == "") { fail(m "::" entry ": index object " p[i] " has syntax " syn[k] ", which maps to no kind"); continue }
		out = out (i > 1 ? "," : "") p[i] ":" kd (implied ? ":implied" : "") (oid[k] in source ? ":ifindex" : "")
	}
	return out
}
BEGIN { FS = OFS = "\t" }
FILENAME == decisions {
	split($0, d, "|")
	verdict[d[2]] = d[1]; reason[d[2]] = d[3]; order[++nd] = d[2]
	next
}
{
	k = $1 SUBSEP $3
	oid[k] = $2; tc[k] = $5; syn[k] = $6; how[k] = $8; clause[k] = $9
	if (!$4) next
	if (!($2 in name)) { seq[++no] = $2; name[$2] = $3; from[$2] = $1; access[$2] = $7; syntax[$2] = $6 }
	if ($8 != "-") entry[$2] = 1
	if ($5 ~ /^InterfaceIndex(OrZero)?$/ && !($2 in source)) source[$2] = "tc:" $5
	if ($10) says[$2] = 1
}
END {
	for (i = 1; i <= no; i++) {
		o = seq[i]; nm = name[o]
		if (o in source || !(o in says) || !(parent(o) in entry)) continue
		print "candidate: " from[o] "::" nm " (" syntax[o] "): " (nm in verdict ? verdict[nm] ", " reason[nm] : "NO DECISION") | "cat >&2"
		if (!(nm in verdict)) { fail(nm ": says ifIndex and has no decision"); continue }
		seen[nm] = 1
		if (verdict[nm] == "yes") source[o] = "curated:" reason[nm]
	}
	for (i = 1; i <= nd; i++) {
		if (!(order[i] in seen)) fail(order[i] ": has a decision and is not a candidate")
		if (verdict[order[i]] == "no") print "0" sprintf("%03d", i), "# not an ifIndex: " order[i] ": " reason[order[i]]
	}
	for (i = 1; i <= no; i++) {
		o = seq[i]
		if (o in entry) {
			print key(3, o), "table", o, name[o], parts(from[o], name[o])
		} else if (syntax[o] == "-") {
			# An access without a syntax is a table: its row must be known.
			if (access[o] != "-" && !((o ".1") in entry)) fail(from[o] "::" name[o] ": a table with no INDEX or AUGMENTS")
		} else if (parent(o) in entry) {
			if (o in source) print key(1, o), "column", o, name[o], source[o]
		} else if (access[o] ~ /^read-/) {
			print key(2, o), "scalar", o, name[o]
		}
	}
	close("cat >&2")
	exit bad
}
AWK
awk -v decisions="$tmp/decisions" -f "$tmp/rows.awk" "$tmp/decisions" "$tmp/facts" >"$tmp/keyed"
sort "$tmp/keyed" >"$tmp/sorted"
cut -f 2- "$tmp/sorted" >"$tmp/rows"
want=$(lines "$tmp/keyed")
got=$(lines "$tmp/rows")
[ "$got" = "$want" ] || die "the sort kept $got rows of $want"

counts=$(awk '{ n[$1]++ } END {
	if (!n["column"] || !n["scalar"] || !n["table"]) exit 1
	print n["column"] " columns, " n["scalar"] " scalars, " n["table"] " tables"
}' "$tmp/rows") || die "no column, no scalar or no table"
snmptranslate -V >"$tmp/version" 2>&1
version=$(sed -n 's/^NET-SNMP version: *//p' "$tmp/version")
today=$(date +%Y-%m-%d)
printf '%s\n' "$mibs" >"$tmp/mibs"
miblines=$(sed 's/^/#   /' "$tmp/mibs")
for value in "$counts" "$version" "$today" "$miblines"; do
	[ -n "$value" ] || die "a value of the header is empty"
done
cat >"$tmp/out" <<HEADER
# The ifIndex columns, the scalars and the INDEX clause of every table, as
# walk-profile needs them to renumber the ifIndexes of a walk. It drops the rows
# of an object that is not here.
#
# MIB facts EXTRACTED with net-snmp, not hand-written, except the curated rows
# and the "not an ifIndex" lines, whose reasons are in extract-ifindex.sh.
# The tests READ this file. They do not run snmptranslate, which CI lacks.
#
# Regenerate (needs net-snmp and its MIBs; run from go/cmd/walk-profile):
#   ./extract-ifindex.sh <rfc-mibs>:/usr/share/snmp/mibs > ifindex_columns.tsv
# <rfc-mibs> is a directory with the three MIBs net-snmp does not ship, each cut
# out of its RFC from "DEFINITIONS ::= BEGIN" to "END", with the page headers and
# footers removed: ENTITY-MIB (RFC 4133), OSPF-MIB (RFC 4750), BGP4-MIB (RFC 4273).
# RFC 6933 replaces RFC 4133. It adds the column entPhysicalUUID and keeps the
# tables and their indexes, so this extract serves both.
#
# The script runs, per MIB: snmptranslate -M <dirs> -m <MIB> -Tz, then -Td on
# every OID under .1.3.6.1.2.1. MIBs, the first one winning where two define an OID:
$miblines
# Extracted on:   $today with net-snmp $version
#
# Format, tab-separated:
#   column  oid        name  source   source is tc:<textual convention> or curated:<reason>
#   scalar  oid        name           the OID is without its .0
#   table   entry-oid  name  index    index is name:kind[:implied][:ifindex], comma-separated
# Kinds: int, ipaddr (4 arcs), netaddr (a 1, then 4 arcs), fixed<N> (N arcs),
# octets, inetaddr and oid (a length, then that many arcs; no length if implied).
# $counts
HEADER
cat "$tmp/rows" >>"$tmp/out"
cat "$tmp/out"
