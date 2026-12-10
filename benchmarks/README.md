# ABR-02 Benchmarks & Fixtures

Reproducible fixtures, HTTP Build Cache fixture server, Dockerfiles, and automation scripts for **[ABR-02 (#2): Spike — can Gradle project outputs and incremental history be transferred?](https://github.com/cdsap/agent-build-reuse/issues/2)**.

## Contents

- `fixtures/jvm-multi-module/` — 3-module Java + Kotlin Gradle project (`:core-java`, `:feature-kotlin`, `:app`) containing:
  - Standard Java and Kotlin compilation tasks
  - A deterministic, intentionally non-cacheable but up-to-date-capable task (`:feature-kotlin:generateFeatureManifest`)
  - A deterministic `@LocalState` task (`:feature-kotlin:updateLocalFeatureIndex`)
  - Reproducible JAR outputs (`isPreserveFileTimestamps = false`, `isReproducibleFileOrder = true`)
- `fixtures/android-multi-module/` — Pinned 3-module Android project (`AGP 8.9.1`, `Kotlin 2.1.10`, `compileSdk 35`) with matching non-cacheable up-to-date and `@LocalState` tasks.
- `scripts/http_cache_server.py` — Native Gradle HTTP Build Cache server (`GET`/`PUT`/`HEAD`) with hit/miss/byte instrumentation.
- `scripts/run_abr02_spike.py` — Automated experiment runner executing:
  - Producer 3-iteration workflow (including an intentional failed iteration followed by a valid final build)
  - Variants **A** through **F** across **same-path** and **different-path** checkouts (`>= 5` measured repetitions each)
  - Post-edit (`+1` Kotlin source edit) incremental rebuild checks
  - Stale-state negative tests (changed input, deleted output, tampered archive, incompatible toolchain)
- `docker/Dockerfile.jvm` & `docker/Dockerfile.android` — Pinned Linux containers for isolated producer/consumer runs.

## Running locally (JVM fixture)

```bash
python3 benchmarks/scripts/run_abr02_spike.py --fixture jvm --repetitions 5
```

Outputs are written to `benchmarks/results/abr02-jvm-raw.json` and `benchmarks/results/abr02-jvm-summary.csv`.

## Running in Linux containers

```bash
docker build -f benchmarks/docker/Dockerfile.jvm -t abr02-jvm .
docker run --rm -v "$PWD/benchmarks/results:/workspace/benchmarks/results" abr02-jvm
```

For Android multi-module benchmarking in Linux CI/containers:

```bash
docker build -f benchmarks/docker/Dockerfile.android -t abr02-android .
```
