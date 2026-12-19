#!/bin/sh
cd /lab || exit 1
. ./runtime.sh
mkdir /work/empty
javac -classpath /work/classes -proc:none -Xlint:all -Werror -encoding UTF-8 -d /work/classes /lab/Impact.java
java -cp /work/classes Impact /analysis/src "$CLASSPATH:/inputs/trunk/ressourcen/libs_ext/*" /work/empty plugins > /out/impact.tsv
test -s /out/impact.tsv
wc -l /out/impact.tsv
