#!/bin/sh
cd /lab || exit 1
. ./runtime.sh
javac -classpath /work/classes -proc:none -Xlint:all -Werror -encoding UTF-8 -d /work/classes /lab/Translate.java
translate() {
  target="$1"
  shift
  for file in "/work/$target.json" "/out/$target.json"; do
    java -cp /work/classes Translate "/inputs/trunk/src/jd/plugins/$target.java" "$CLASSPATH" \
      r54386 "jd.plugins.$(echo "$target" | tr / .)" "$@" > "$file"
    test -s "$file"
  done
  cmp "/work/$target.json" "/out/$target.json"
  for file in "/work/$target.typed" "/out/$target.typed"; do
    java -Djd2j.typed=true -cp /work/classes Translate "/inputs/trunk/src/jd/plugins/$target.java" "$CLASSPATH" \
      r54386 "jd.plugins.$(echo "$target" | tr / .)" "$@" > "$file"
    test -s "$file"
  done
  cmp "/work/$target.typed" "/out/$target.typed"
}
mkdir -p /work/hoster /out/hoster /work/decrypter /out/decrypter
translate hoster/HightailCom correctDownloadLink requestFileInformation
translate decrypter/PinterestComShorturl createNewBrowserInstance decryptIt
translate hoster/AmazonCloud getPage
