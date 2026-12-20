#!/bin/sh
set -eu
umask 077
sh /lab/translate.sh
sh /lab/bridge.sh
python3 /lab/differential.py
