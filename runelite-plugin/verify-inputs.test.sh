#!/usr/bin/env bash
# Run after ./gradlew build so the dependency test works offline.
set -euo pipefail
cd "$(dirname "$0")"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

# Exercise the real wrapper on a fresh cache and a local stand-in for the
# distribution. A broken URL or unzip failure is not checksum validation.
mkdir -p "$work/gradle/wrapper"
cp gradlew "$work/"
cp gradle/wrapper/gradle-wrapper.jar "$work/gradle/wrapper/"
printf 'unexpected distribution\n' > "$work/gradle.zip"
sed "s|^distributionUrl=.*|distributionUrl=file://$work/gradle.zip|" \
  gradle/wrapper/gradle-wrapper.properties > "$work/gradle/wrapper/gradle-wrapper.properties"
if GRADLE_USER_HOME="$work/cache" "$work/gradlew" --version > "$work/wrapper.log" 2>&1; then
  echo "Unexpected distribution accepted" >&2
  exit 1
fi
grep -q 'Verification of Gradle distribution failed' "$work/wrapper.log" || {
  cat "$work/wrapper.log" >&2
  exit 1
}
echo 'ok   wrapper rejected a changed distribution'

# Change the expected digest only in a disposable project. The copy resolves
# the same client jar without overwriting any developer's cache entries.
cp build.gradle settings.gradle gradle.lockfile "$work/"
mkdir -p "$work/src/main/java"
printf 'class Fixture {}\n' > "$work/src/main/java/Fixture.java"
sed '/<artifact name="client-.*\.jar">/ { n
  s/value="[a-f0-9]*"/value="0000000000000000000000000000000000000000000000000000000000000000"/
}' gradle/verification-metadata.xml > "$work/gradle/verification-metadata.xml"
if ./gradlew --offline --no-build-cache --project-dir "$work" compileJava > "$work/dependencies.log" 2>&1; then
  echo "Unexpected client jar accepted" >&2
  exit 1
fi
grep -q 'Dependency verification failed' "$work/dependencies.log" && \
  grep -Eq 'client-[0-9.]+\.jar' "$work/dependencies.log" || {
  cat "$work/dependencies.log" >&2
  exit 1
}
echo 'ok   Gradle rejected a mismatched client jar'
