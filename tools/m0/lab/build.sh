#!/bin/sh
set -eu
export ANT_OPTS="-Xmx3g -Duser.home=/work -Djdk.xml.entityExpansionLimit=1000"
cd /inputs/trunk
ant -Dbasedir=/inputs/trunk -Dworking=/out/standalone -f build/newBuild/build_standalone.xml
cd /out/standalone/dist
test -s Core.jar
test -s JDownloader.jar
test -s jd/plugins/hoster/HightailCom.class
test -s jd/plugins/decrypter/PinterestComShorturl.class
sha256sum Core.jar JDownloader.jar jd/plugins/hoster/HightailCom.class jd/plugins/decrypter/PinterestComShorturl.class
