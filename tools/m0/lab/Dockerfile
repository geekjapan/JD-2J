FROM ubuntu@sha256:562111b88caa79c71391c0c4d3c2114a7d5c35915c20561fd893cb1e07929e6b
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends openjdk-21-jdk-headless ant python3 procps time && java -version && ant -version
ENV JAVA_HOME=/usr/lib/jvm/java-21-openjdk-arm64
WORKDIR /work
USER 65534:65534
