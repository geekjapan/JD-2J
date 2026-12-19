#!/bin/sh
cd /lab || exit 1
. ./runtime.sh
javac -proc:none -encoding UTF-8 -d /work/classes /lab/Bridge.java
python3 /lab/replay.py || { cp /work/bridge.log /out/failed.log; exit 1; }
