#!/bin/sh
set -eu
umask 077
python3 -I /lab/guard.py </dev/null >/dev/null
python3 -I /adapter/limits.py </dev/null
mkdir -p /work/jd/libs /work/home /work/classes
cd /work/jd
dist=/build/standalone/dist
for item in jd themes translations build.json Core.jar JDownloader.jar; do
    cp -R "$dist/$item" .
done
for item in JDGUI.jar bcprov-jdk15on.jar js.jar; do
    cp "$dist/libs/$item" libs/
done
export CLASSPATH="/work/classes:.:Core.jar:JDownloader.jar:libs/JDGUI.jar:libs/bcprov-jdk15on.jar:libs/js.jar"
export JAVA_TOOL_OPTIONS="-Djava.awt.headless=true -DBuildDecisions=false -Duser.home=/work/home -DROOT=/work/jd -XX:ActiveProcessorCount=2 -Xmx768m"
javac -proc:none -encoding UTF-8 -d /work/classes /lab/Bridge.java /adapter/Wire.java /adapter/Offline.java </dev/null
exec java Offline
