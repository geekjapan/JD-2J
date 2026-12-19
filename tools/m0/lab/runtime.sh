#!/bin/sh
set -eu
mkdir -p /work/jd /work/classes /work/home
cd /work/jd
for item in Core.jar JDownloader.jar jd libs extensions themes translations build.json; do test -e "$item" || cp -R "/build/standalone/dist/$item" .; done
cp_path=".:Core.jar:JDownloader.jar:$(find libs extensions -type f -name '*.jar' | LC_ALL=C sort | paste -sd:)"
export CLASSPATH="/work/classes:$cp_path"
export JAVA_TOOL_OPTIONS="-Djava.awt.headless=true -DBuildDecisions=false -Duser.home=/work/home -DROOT=/work/jd -XX:ActiveProcessorCount=4 -Xmx2500m"
