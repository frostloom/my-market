#!/bin/sh
# Starts the adapter, with JFR only when the run is a profiling pass.
#
# A timed run must not carry a profiler: JFR's sampling thread competes with the
# workload and changes the very number being measured. run-suite.py therefore
# runs the load with JFR off, and takes the profile afterwards with
# JFR_ENABLE=1, where throughput does not matter.
#
# JVM options go through JAVA_OPTS, never argv: /bench/bin/java is Gradle's
# launcher script, and it passes argv after the main class through to the
# application, so "-XX:StartFlightRecording" there becomes an argument the app
# never reads and the recording never starts.
set -e
if [ "${JFR_ENABLE:-0}" = "1" ]; then
    JAVA_OPTS="-XX:StartFlightRecording=settings=profile,dumponexit=true,filename=/tmp/recording.jfr"
    export JAVA_OPTS
fi
exec /bench/bin/java
