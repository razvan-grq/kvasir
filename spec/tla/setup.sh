#!/bin/bash
set -euo pipefail

# TLA+ Tools Setup Script
# Downloads tla2tools.jar and verifies Java 11+ is available

TLA_DIR="$(cd "$(dirname "$0")" && pwd)"
JAR_PATH="$TLA_DIR/lib/tla2tools.jar"
TLA2TOOLS_VERSION="1.8.0"
TLA2TOOLS_URL="https://github.com/tlaplus/tlaplus/releases/download/v${TLA2TOOLS_VERSION}/tla2tools.jar"
MAVEN_URL="https://repo1.maven.org/maven2/org/lamport/tla2tools/${TLA2TOOLS_VERSION}/tla2tools-${TLA2TOOLS_VERSION}.jar"

# Check Java version
if ! command -v java &>/dev/null; then
  echo "ERROR: Java not found. TLA+ tools require Java 11+."
  echo "Install with: brew install openjdk@11"
  exit 1
fi

JAVA_VER=$(java -version 2>&1 | head -1 | sed 's/.*"\([0-9]*\)\..*/\1/')
if [ "$JAVA_VER" -lt 11 ]; then
  echo "ERROR: Java $JAVA_VER found, but TLA+ tools require Java 11+."
  exit 1
fi
echo "OK: Java $JAVA_VER found."

# Download tla2tools.jar if missing
mkdir -p "$TLA_DIR/lib"
if [ -f "$JAR_PATH" ]; then
  echo "OK: tla2tools.jar already present at $JAR_PATH"
else
  echo "Downloading tla2tools.jar v${TLA2TOOLS_VERSION}..."
  # Try GitHub releases first, then Maven Central
  if curl -fsSL -L -o "$JAR_PATH" "$TLA2TOOLS_URL" 2>/dev/null; then
    echo "OK: Downloaded from GitHub releases."
  elif curl -fsSL -L -o "$JAR_PATH" "$MAVEN_URL" 2>/dev/null; then
    echo "OK: Downloaded from Maven Central."
  else
    echo "ERROR: could not download tla2tools.jar. Place it at $JAR_PATH"
    exit 1
  fi
fi

# TLC exits non-zero for -h, so look at its output instead. Java's own error also names TLC.
help_text=$(java -cp "$JAR_PATH" tlc2.TLC -h 2>&1 || true)
if [[ "$help_text" != *"model checking"* ]]; then
  echo "ERROR: $JAR_PATH does not run. Delete it and run this script again."
  exit 1
fi
echo "Setup complete. JAR at: $JAR_PATH"
