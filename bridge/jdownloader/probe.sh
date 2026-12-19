#!/bin/sh
set -eu
umask 077
python3 -I /lab/guard.py
exec python3 -I /adapter/limits.py stress
