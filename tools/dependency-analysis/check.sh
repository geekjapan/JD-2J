#!/bin/sh
set -eu
tool="$(dirname "$0")/PluginCandidates.java"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/jd/plugins/hoster" "$work/jd/plugins/decrypter"
cat > "$work/jd/plugins/hoster/Sample.java" <<'JAVA'
package jd.plugins.hoster;
@HostPlugin class Sample { static { System.exit(2); } }
@HostPlugin abstract class Base {}
class Helper { String text = "@HostPlugin"; }
JAVA
cat > "$work/jd/plugins/decrypter/Links.java" <<'JAVA'
package jd.plugins.decrypter;
@jd.plugins.DecrypterPlugin class Links {}
JAVA
java "$tool" "$work" > "$work/actual"
cat > "$work/expected" <<'TSV'
kind	status	class	file
DecrypterPlugin	candidate	jd.plugins.decrypter.Links	jd/plugins/decrypter/Links.java
HostPlugin	abstract	jd.plugins.hoster.Base	jd/plugins/hoster/Sample.java
HostPlugin	candidate	jd.plugins.hoster.Sample	jd/plugins/hoster/Sample.java
HostPlugin	unmarked	jd.plugins.hoster.Helper	jd/plugins/hoster/Sample.java
TSV
diff -u "$work/expected" "$work/actual"
printf 'class Broken {\n' >> "$work/jd/plugins/hoster/Sample.java"
if java "$tool" "$work" > "$work/actual" 2> "$work/error"; then
    exit 1
fi
grep -q 'Parse failed' "$work/error"
test ! -s "$work/actual"
