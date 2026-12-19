#!/bin/sh
set -eu
sh /lab/translate.sh
sh /lab/bridge.sh
python3 /lab/differential.py
