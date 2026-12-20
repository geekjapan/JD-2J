#!/bin/sh
cd /lab || exit 1
. ./runtime.sh
umask 077
javac -classpath /work/classes -proc:none -Xlint:all -Werror -encoding UTF-8 -d /work/classes /lab/Analyze.java
java -cp /work/classes Analyze /inputs/trunk/src /out "$CLASSPATH:/inputs/trunk/ressourcen/libs_ext/*" entries
wc -l /out/*.tsv
