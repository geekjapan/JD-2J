#!/bin/sh
cd /lab || exit 1
. ./runtime.sh
javac -proc:none -encoding UTF-8 -d /work/classes /lab/Registry.java
java Registry /out/registry.tsv
