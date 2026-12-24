#!/bin/sh
# Seed writable wrapper locks and module metadata on the first Java call.
# Leave explicit Gradle homes alone, including the wrapper checksum probe.
set -eu
if [ "${HOME:-}" = /tmp/home ] && [ -z "${GRADLE_USER_HOME:-}" ]; then
  export GRADLE_USER_HOME="$HOME/.gradle"
  if [ ! -e "$HOME/.gradle-seeded" ]; then
    (
      flock 9
      if [ ! -e "$HOME/.gradle-seeded" ]; then
        mkdir -p "$GRADLE_USER_HOME/caches"
        cp -Rn /opt/gradle/wrapper "$GRADLE_USER_HOME/"
        cp -Rn /opt/gradle/caches/modules-2 "$GRADLE_USER_HOME/caches/"
        # Retire idle OkHttp threads before the 512-task cgroup fills.
        echo 'allprojects { tasks.withType(Test).configureEach { forkEvery = 5 } }' > "$GRADLE_USER_HOME/init.gradle"
        touch "$HOME/.gradle-seeded"
      fi
    ) 9>"$HOME/.gradle-seed.lock"
  fi
fi
exec /opt/jdk/bin/java "$@"
