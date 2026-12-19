#!/bin/sh
cd /lab || exit 1
. ./runtime.sh
javac -classpath /work/classes -proc:none -Xlint:all -Werror -encoding UTF-8 -d /work/classes /lab/Translate.java
source_file="/analysis/src/$(echo "$MAPPER" | tr . /).java"
if java -Djd2j.typed=true -Djd2j.sources=/analysis/src -cp /work/classes Translate "$source_file" "$CLASSPATH:/inputs/trunk/ressourcen/libs_ext/*" "$REVISION" "$MAPPER" normalize > /work/mapper.typed 2>/work/diagnostic; then
  test -s /work/mapper.typed
  cp /work/mapper.typed /out/mapper.typed
else
  test "$?" -eq 2
  tail -n 1 /work/diagnostic > /out/translation-error
fi
