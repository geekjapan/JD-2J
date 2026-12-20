#!/bin/sh
cd /lab || exit 1
. ./runtime.sh
umask 077
javac -classpath /work/classes -proc:none -encoding UTF-8 -Xlint:all -Werror -d /work/classes /lab/Translate.java
javac -proc:none -encoding UTF-8 -d /work/classes /lab/FeatureProbe.java
python3 /lab/features.py
