# Copyright 2026 Ronny Trommer <ronny@no42.org>
# SPDX-License-Identifier: Apache-2.0
#
# Gradle. Pinned by the gradlew wrapper when present. Formatting needs the spotless plugin.
# audit uses trivy fs on gradle.lockfile (enable dependency locking) and needs no API key.
GRADLE ?= $(if $(wildcard gradlew),./gradlew,gradle)
GRADLE_FLAGS ?= --no-daemon --console=plain -q
CACHE_PATHS += ~/.gradle/caches ~/.gradle/wrapper
LOCKFILES += gradle.lockfile gradle/wrapper/gradle-wrapper.properties
# Runners and package managers preset JAVA_HOME to their own JDK, and the wrapper prefers it over PATH.
# Point it at the JDK pinned in mise.toml once mise has installed it.
MISE_JAVA_HOME := $(shell mise where java 2>/dev/null)
ifneq ($(MISE_JAVA_HOME),)
export JAVA_HOME := $(MISE_JAVA_HOME)
endif

setup::
	$(GRADLE) $(GRADLE_FLAGS) dependencies >/dev/null

fmt::
	$(GRADLE) $(GRADLE_FLAGS) spotlessApply

fmt-check::
	$(GRADLE) $(GRADLE_FLAGS) spotlessCheck

lint::
	$(GRADLE) $(GRADLE_FLAGS) check -x test -x spotlessCheck

test::
	@mkdir -p build/reports
	$(GRADLE) $(GRADLE_FLAGS) test; s=$$?; find . -path '*/test-results/test/TEST-*.xml' -exec cp {} build/reports/ \; 2>/dev/null; exit $$s

build::
	$(GRADLE) $(GRADLE_FLAGS) assemble
	jar=$$(find build/libs -maxdepth 1 -name '$(NAME)-*.jar' ! -name '*-sources.jar' ! -name '*-javadoc.jar' ! -name '*-tests.jar' ! -name '*-plain.jar'); \
	[ "$$(printf '%s\n' "$$jar" | grep -c .)" -eq 1 ] || { echo "error: expected exactly one jar, got: $$jar" >&2; exit 1; }; \
	cp "$$jar" build/

audit::
	@$(call require,trivy)
	$(TRIVY) fs --scanners vuln --exit-code 1 --severity HIGH,CRITICAL --ignore-unfixed --skip-dirs target,build .

release-build::
	@mkdir -p dist
	$(GRADLE) $(GRADLE_FLAGS) assemble
	jar=$$(find build/libs -maxdepth 1 -name '$(NAME)-*.jar' ! -name '*-sources.jar' ! -name '*-javadoc.jar' ! -name '*-tests.jar' ! -name '*-plain.jar'); \
	[ "$$(printf '%s\n' "$$jar" | grep -c .)" -eq 1 ] || { echo "error: expected exactly one jar, got: $$jar" >&2; exit 1; }; \
	cp "$$jar" dist/$(NAME)_$(VERSION).jar
