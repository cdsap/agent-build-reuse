(() => {
  "use strict";

  // ---------------------------------------------------------------------------
  // 1. Pipeline interactive stages
  // ---------------------------------------------------------------------------
  const PIPELINE_STAGES = {
    agent: {
      nodeId: "node-agent",
      title: "1. Remote Coding Agent (Producer)",
      detail:
        "Runs normal Gradle builds with --build-cache, quiesces daemons (--quiesce), auto-discovers all included modules + build-logic (--auto-discover-gradle), packs balanced output shards (--bundle-shards 16), signs manifest with HMAC-SHA256, and binds commit + tree SHA."
    },
    gcp: {
      nodeId: "node-gcp",
      title: "2. Scale-to-Zero Cloud Run v2 + Ephemeral GCS",
      detail:
        "Pure-Go server (512 MiB RAM, zero external deps). Enforces separate PRODUCER_WRITE vs CI_READ tokens, verifies keyless GitHub Actions RS256 OIDC JWTs, and mints short-lived GCS V4 Signed GET/PUT URLs for blobs >= 4 MiB — bypassing Cloud Run's 32 MiB HTTP/1.1 cap."
    },
    ci: {
      nodeId: "node-ci",
      title: "3. GitHub Actions CI Consumer (Keyless OIDC)",
      detail:
        "Stacks cleanly on official gradle/actions/setup-gradle@v6 using prebuilt static v0.1.2 CLI (zero Go setup). Verifies X-ABR-Signature + SHA-256, restores via same-filesystem atomic rename in 0.92s–3.02s, and turns up to 99.6% of Gradle tasks UP-TO-DATE (fail-open)."
    },
    pr: {
      nodeId: "node-ci",
      title: "4. PR Merge Commits & Incremental Rebuilds",
      detail:
        "When GitHub tests a synthetic PR merge commit or a +1 file follow-up, --fallback-ancestors walks HEAD^2 first to restore the agent's nearest parent checkpoint (ANCESTOR_FALLBACK) — keeping 96.6%–98.0% of tasks UP-TO-DATE while incrementally compiling only changed modules."
    }
  };

  function setPipelineStage(stageKey) {
    const stage = PIPELINE_STAGES[stageKey] || PIPELINE_STAGES.agent;
    document.querySelectorAll(".stage-pill").forEach((btn) => {
      btn.classList.toggle("active", btn.dataset.stage === stageKey);
    });
    document.querySelectorAll(".node-box").forEach((box) => {
      box.classList.toggle("highlighted", box.id === stage.nodeId);
    });
    const cap = document.getElementById("pipeline-caption-text");
    if (cap) {
      cap.innerHTML = `<strong>${stage.title}:</strong> ${stage.detail}`;
    }
  }

  // ---------------------------------------------------------------------------
  // 2. Verified Benchmark Datasets (100% live GCP Cloud Run + GCS + GHA runs)
  // ---------------------------------------------------------------------------
  const BENCHMARKS = {
    nowinandroid: {
      name: "android/nowinandroid (:app:assembleDemoDebug)",
      subtitle:
        "Google's real-world Android app: 36 modules + build-logic, Compose + Hilt + KSP + Room + Protobuf + AGP, Gradle 9.7.1, native CC + Isolated Projects, 551 actionable tasks.",
      runId: "49281471544",
      runUrl: "https://github.com/cdsap/agent-build-reuse/actions/runs/49281471544",
      maxSeconds: 155,
      bars: [
        {
          label: "Clean CI (setup-gradle@v6, --no-build-cache)",
          total: 150.7,
          restore: 0,
          cls: "seg-clean",
          valText: "150.7 s (baseline)"
        },
        {
          label: "Warm GCS HttpBuildCache (setup-gradle@v6)",
          total: 34.4,
          restore: 0,
          cls: "seg-http",
          valText: "34.4 s (-77.2% vs clean)"
        },
        {
          label: "ABR Keyless OIDC Sharded Restore (v0.1.2, 16 shards)",
          total: 25.8,
          restore: 3.02,
          cls: "seg-abr",
          valText: "25.8 s (-82.9% vs clean, -25.0% vs HTTP cache)"
        },
        {
          label: "ABR PR Merge + 1 Kotlin Edit (SettingsViewModel.kt)",
          total: 50.6,
          restore: 3.73,
          cls: "seg-pr",
          valText: "50.6 s (-66.4% vs clean, ANCESTOR_FALLBACK)"
        }
      ],
      taskTotal: 551,
      tasks: [
        { label: "Clean CI", ex: 551, fc: 0, utd: 0 },
        { label: "Warm HTTP Cache", ex: 234, fc: 317, utd: 0 },
        { label: "ABR Exact Restore", ex: 2, fc: 0, utd: 549 },
        { label: "ABR PR Merge (+1 file)", ex: 19, fc: 0, utd: 532 }
      ],
      facts: [
        "<strong>Why ABR beat Warm HTTP Cache by 25.0%:</strong> Remote Build Cache still had to re-run <strong>234 non-cacheable Android tasks</strong> (resource merging, DEX, JAR packaging). ABR turned <strong>549 / 551 tasks (99.6%) UP-TO-DATE</strong>.",
        "<strong>Only 2 tasks ran on exact commit:</strong> <code>:app:validateSigningDemoDebug</code> and <code>:app:packageDemoDebug</code> (signing with the fresh runner's ephemeral <code>debug.keystore</code>).",
        "<strong>Direct GCS V4 Signed URL offload:</strong> The <strong>71.4 MiB</strong> <code>:app/build</code> shard streamed straight to/from GCS (<code>directUploadUrls=1</code>, <code>directRedirects=1</code>), bypassing Cloud Run's 32 MiB limit in <strong>3.02 s</strong>.",
        "<strong>Smaller GCS footprint than HTTP cache:</strong> <strong>84.87 MiB</strong> for ABR checkpoint blobs (205.2 MB → 85.0 MB, 6,533 files) vs <strong>107.95 MiB</strong> for Gradle's native HTTP cache."
      ]
    },
    jvm200: {
      name: "200-Module JVM (cdsap/ProjectGenerator v0.7.3)",
      subtitle:
        "202 module directories, 24,434 output files (128.3 MB uncompressed → 24.3 MB compressed), 809 Gradle tasks, Gradle 9.7.1, Temurin JDK 23, setup-gradle@v6.",
      runId: "49189187193",
      runUrl: "https://github.com/cdsap/agent-build-reuse/actions/runs/49189187193",
      maxSeconds: 125,
      bars: [
        {
          label: "Clean CI (setup-gradle@v6, --no-build-cache)",
          total: 106.6,
          restore: 0,
          cls: "seg-clean",
          valText: "106.6 s (baseline)"
        },
        {
          label: "Warm GCS HttpBuildCache (setup-gradle@v6)",
          total: 109.8,
          restore: 0,
          cls: "seg-http",
          valText: "109.8 s (406 non-cacheable tasks ran)"
        },
        {
          label: "ABR Sharded Archive (16 shards, keyless OIDC)",
          total: 46.9,
          restore: 1.97,
          cls: "seg-abr",
          valText: "46.9 s (-56.0% vs clean, -57.3% vs HTTP cache)"
        },
        {
          label: "ABR Batched Gzip CAS (11,093 unique blobs)",
          total: 77.9,
          restore: 10.6,
          cls: "seg-pr",
          valText: "77.9 s (-36.6% vs clean, 1.73 s 2nd dedup)"
        },
        {
          label: "ABR PR Merge + 1 Kotlin File Edit (ANCESTOR_FALLBACK)",
          total: 79.1,
          restore: 2.58,
          cls: "seg-pr",
          valText: "79.1 s (-25.8% vs clean, 16 EX / 793 UTD)"
        }
      ],
      taskTotal: 809,
      tasks: [
        { label: "Clean CI", ex: 608, fc: 0, utd: 201 },
        { label: "Warm HTTP Cache", ex: 406, fc: 202, utd: 201 },
        { label: "ABR Exact Restore", ex: 0, fc: 0, utd: 809 },
        { label: "ABR PR Merge (+1 file)", ex: 16, fc: 0, utd: 793 }
      ],
      facts: [
        "<strong>Sub-2-second WAN restore at 200 modules:</strong> All 202 build directories (<strong>24,434 files, 128.3 MB</strong>) restored over WAN via keyless OIDC in <strong>1.97 s</strong>.",
        "<strong>Zero executed tasks (0 EX / 809 UTD):</strong> Cut total CI wall-clock time by <strong>56.0% vs Clean</strong> and <strong>57.3% vs Warm GCS HttpBuildCache</strong>.",
        "<strong>Batched Gzip CAS cross-run deduplication:</strong> 24,434 files collapsed to 11,093 unique blobs with <strong>3,229 cross-run dedup hits</strong> and <strong>1.73 s</strong> 2nd capture."
      ]
    },
    jvm120: {
      name: "120-Module JVM (cdsap/ProjectGenerator v0.7.3)",
      subtitle:
        "122 module directories, 14,757 output files (77.3 MB uncompressed → 14.5 MB compressed), 489 Gradle tasks, Gradle 9.7.1, Temurin JDK 23, setup-gradle@v6.",
      runId: "49187575591",
      runUrl: "https://github.com/cdsap/agent-build-reuse/actions/runs/49187575591",
      maxSeconds: 80,
      bars: [
        {
          label: "Clean CI (setup-gradle@v6, --no-build-cache)",
          total: 67.0,
          restore: 0,
          cls: "seg-clean",
          valText: "67.0 s (baseline)"
        },
        {
          label: "Warm GCS HttpBuildCache (setup-gradle@v6)",
          total: 42.5,
          restore: 0,
          cls: "seg-http",
          valText: "42.5 s (-36.6% vs clean)"
        },
        {
          label: "ABR Sharded Archive (16 shards, keyless OIDC)",
          total: 26.0,
          restore: 0.92,
          cls: "seg-abr",
          valText: "26.0 s (-61.1% vs clean, -38.7% vs HTTP cache)"
        },
        {
          label: "ABR PR Merge + 1 Kotlin File Edit (ANCESTOR_FALLBACK)",
          total: 31.0,
          restore: 2.74,
          cls: "seg-pr",
          valText: "31.0 s (-53.6% vs clean, 10 EX / 479 UTD)"
        },
        {
          label: "ABR Batched Gzip CAS (28 batch PUTs / 27 GETs)",
          total: 52.3,
          restore: 6.35,
          cls: "seg-pr",
          valText: "52.3 s (-32.2% vs clean, 0.85 s 2nd dedup)"
        }
      ],
      taskTotal: 489,
      tasks: [
        { label: "Clean CI", ex: 368, fc: 0, utd: 121 },
        { label: "Warm HTTP Cache", ex: 246, fc: 122, utd: 121 },
        { label: "ABR Exact Restore", ex: 0, fc: 0, utd: 489 },
        { label: "ABR PR Merge (+1 file)", ex: 10, fc: 0, utd: 479 }
      ],
      facts: [
        "<strong>Sub-second WAN restore (922 ms):</strong> Packing 122 modules into 16 balanced shards + same-filesystem atomic rename cut WAN restore from <code>2.54 s</code> → <strong>0.92 s</strong> (2.75× faster).",
        "<strong>Beats Warm HTTP Build Cache by 38.7%:</strong> <strong>26.0 s</strong> total vs <strong>42.5 s</strong> warm HTTP cache and <strong>67.0 s</strong> clean CI.",
        "<strong>PR merge incremental rebuild in 31.0 s:</strong> Only <strong>10 of 489 tasks</strong> compiled incrementally after mutating a Kotlin file on a synthetic GitHub PR merge commit."
      ]
    },
    evolution: {
      name: "CAS & Restore Scale Engineering (Round 2 → Round 5)",
      subtitle:
        "Measured live WAN improvements across Cloud Run v2 + GCS as we added worker pools, HTTP/2 pooling, binary+gzip CAS batching, sharded bundles, same-FS staging, and presence caching.",
      runId: "49188353845",
      runUrl: "https://github.com/cdsap/agent-build-reuse/actions/runs/49188353845",
      maxSeconds: 70,
      bars: [
        {
          label: "Round 2: Sequential CAS Capture (507 blobs)",
          total: 68.4,
          restore: 0,
          cls: "seg-clean",
          valText: "68.4 s (sequential HTTP)"
        },
        {
          label: "Round 3: 16-Worker Concurrent CAS (507 blobs)",
          total: 6.4,
          restore: 0,
          cls: "seg-http",
          valText: "6.4 s (10.7× faster)"
        },
        {
          label: "Round 4: 120m Unbatched CAS Restore (6,868 blobs)",
          total: 35.0,
          restore: 0,
          cls: "seg-clean",
          valText: "35.0 s (7,134 OIDC reqs)"
        },
        {
          label: "Round 5: 120m Batched Gzip CAS Restore (27 batch GETs)",
          total: 6.35,
          restore: 0,
          cls: "seg-abr",
          valText: "6.35 s (5.5× faster, 33× fewer requests)"
        },
        {
          label: "Round 5: 120m CAS 2nd Dedup Capture (6,868 digests)",
          total: 0.85,
          restore: 0,
          cls: "seg-abr",
          valText: "0.85 s (7.8× faster, 0 B uploaded)"
        },
        {
          label: "Round 5: 120m Sharded Archive Restore (14,757 files)",
          total: 0.92,
          restore: 0,
          cls: "seg-abr",
          valText: "0.92 s (2.75× faster than 129 unsharded ZIPs)"
        }
      ],
      taskTotal: 100,
      tasks: [
        { label: "OIDC Req Reduction (33×)", ex: 3, fc: 0, utd: 97 },
        { label: "CAS 2nd Capture Dedup", ex: 0, fc: 0, utd: 100 },
        { label: "Android Now in Android UTD", ex: 0.4, fc: 0, utd: 99.6 },
        { label: "200m JVM Exact UTD", ex: 0, fc: 0, utd: 100 }
      ],
      facts: [
        "<strong>Binary + Gzip CAS Batching (ABR-32):</strong> Collapsed 6,868 individual blob transfers into <strong>28 batch PUTs / 27 batch GETs</strong>, cutting 120m OIDC requests from 7,134 → 216 (<strong>33× reduction</strong>).",
        "<strong>Same-FS Atomic Staging (ABR-37):</strong> Staging under <code>.agent-build-reuse/.tmp/</code> eliminated cross-device <code>/tmp</code> copies with O(1) <code>os.Rename</code>.",
        "<strong>Bounded RAM Streaming (ABR-36):</strong> Disk-spilling server & CLI buffers keep peak RAM bounded even on 512 MiB Cloud Run instances and 205 MB Android builds."
      ]
    }
  };

  function renderBenchmark(key) {
    const data = BENCHMARKS[key] || BENCHMARKS.nowinandroid;
    document.querySelectorAll(".bench-tab").forEach((btn) => {
      btn.classList.toggle("active", btn.dataset.bench === key);
    });
    const titleEl = document.getElementById("bench-title");
    const subEl = document.getElementById("bench-sub");
    const runLink = document.getElementById("bench-run-link");
    const barsEl = document.getElementById("bench-bars");
    const tasksEl = document.getElementById("bench-tasks");
    const factsEl = document.getElementById("bench-facts");

    if (titleEl) titleEl.textContent = data.name;
    if (subEl) subEl.textContent = data.subtitle;
    if (runLink) {
      runLink.href = data.runUrl;
      runLink.textContent = `Verified Live Run #${data.runId} ↗`;
    }

    if (barsEl) {
      barsEl.innerHTML = data.bars
        .map((b) => {
          const restorePct = b.restore > 0 ? Math.max(2.5, (b.restore / data.maxSeconds) * 100) : 0;
          const gradlePct = Math.max(3, ((b.total - b.restore) / data.maxSeconds) * 100);
          return `
            <div class="bar-row">
              <div class="bar-row-head">
                <span class="bar-row-label">${b.label}</span>
                <span class="bar-row-val">${b.valText}</span>
              </div>
              <div class="bar-track">
                ${
                  restorePct > 0
                    ? `<div class="bar-seg seg-restore" data-target="${restorePct.toFixed(1)}" style="width:0%" title="WAN Restore: ${b.restore}s"></div>`
                    : ""
                }
                <div class="bar-seg ${b.cls}" data-target="${gradlePct.toFixed(1)}" style="width:0%">${b.total}s</div>
              </div>
            </div>
          `;
        })
        .join("");

      requestAnimationFrame(() => {
        barsEl.querySelectorAll(".bar-seg").forEach((seg) => {
          seg.style.width = `${seg.dataset.target}%`;
        });
      });
    }

    if (tasksEl) {
      tasksEl.innerHTML = data.tasks
        .map((t) => {
          const total = t.ex + t.fc + t.utd || 1;
          const utdPct = (t.utd / total) * 100;
          const fcPct = (t.fc / total) * 100;
          const exPct = (t.ex / total) * 100;
          const summary =
            key === "evolution"
              ? `${t.utd}% saved`
              : `${t.utd} UTD · ${t.fc} FC · ${t.ex} EX`;
          const fmtPct = (p) => (p > 99 && p < 100 ? p.toFixed(1) : `${Math.round(p)}`);
          return `
            <div class="bar-row">
              <div class="bar-row-head">
                <span class="bar-row-label">${t.label}</span>
                <span class="bar-row-val">${summary}</span>
              </div>
              <div class="bar-track">
                ${utdPct > 0 ? `<div class="bar-seg seg-utd" data-target="${utdPct.toFixed(1)}" style="width:0%">${utdPct > 18 ? `${fmtPct(utdPct)}% UTD` : ""}</div>` : ""}
                ${fcPct > 0 ? `<div class="bar-seg seg-fc" data-target="${fcPct.toFixed(1)}" style="width:0%">${fcPct > 18 ? `${fmtPct(fcPct)}% FC` : ""}</div>` : ""}
                ${exPct > 0 ? `<div class="bar-seg seg-ex" data-target="${exPct.toFixed(1)}" style="width:0%">${exPct > 18 ? `${fmtPct(exPct)}% EX` : ""}</div>` : ""}
              </div>
            </div>
          `;
        })
        .join("");

      requestAnimationFrame(() => {
        tasksEl.querySelectorAll(".bar-seg").forEach((seg) => {
          seg.style.width = `${seg.dataset.target}%`;
        });
      });
    }

    if (factsEl) {
      factsEl.innerHTML = data.facts.map((f) => `<li>${f}</li>`).join("");
    }
  }

  // ---------------------------------------------------------------------------
  // 3. Interactive Live Build Race Simulator
  // ---------------------------------------------------------------------------
  const RACE_DATASETS = {
    nowinandroid: {
      meta: "android/nowinandroid · :app:assembleDemoDebug · 551 actionable tasks · 20x playback speed",
      maxRealSec: 150.7,
      speedupFactor: 22,
      lanes: [
        {
          id: "abr",
          title: "ABR Keyless OIDC Sharded Restore",
          badge: "WINNER · 5.8× FASTER",
          badgeCls: "badge-emerald",
          fillCls: "abr",
          restoreSec: 3.02,
          totalSec: 25.8,
          finalStatus: "DONE · 549 UP-TO-DATE / 2 EXECUTED (99.6% UTD)",
          sub: "3.02s direct GCS V4 signed restore (23 artifacts, 85.0 MB) + 22.8s Gradle",
          winner: true
        },
        {
          id: "http",
          title: "Warm GCS HttpBuildCache",
          badge: "NATIVE GRADLE CACHE",
          badgeCls: "badge-amber",
          fillCls: "http",
          restoreSec: 0,
          totalSec: 34.4,
          finalStatus: "DONE · 317 FROM-CACHE / 234 EXECUTED",
          sub: "234 non-cacheable Android merge/DEX/packaging tasks still re-executed",
          winner: false
        },
        {
          id: "pr",
          title: "ABR PR Merge + 1 Kotlin Edit",
          badge: "ANCESTOR_FALLBACK",
          badgeCls: "badge-cyan",
          fillCls: "pr",
          restoreSec: 3.73,
          totalSec: 50.6,
          finalStatus: "DONE · 532 UP-TO-DATE / 19 EXECUTED (96.6% UTD)",
          sub: "Mutated SettingsViewModel.kt on synthetic PR merge commit; incremental rebuild",
          winner: false
        },
        {
          id: "clean",
          title: "Clean CI (setup-gradle@v6)",
          badge: "BASELINE",
          badgeCls: "badge-rose",
          fillCls: "clean",
          restoreSec: 0,
          totalSec: 150.7,
          finalStatus: "DONE · 551 EXECUTED / 0 UP-TO-DATE",
          sub: "Dependencies warm via setup-gradle@v6, --no-build-cache",
          winner: false
        }
      ]
    },
    jvm200: {
      meta: "200-Module JVM · assemble · 809 tasks · 24,434 files · 18x playback speed",
      maxRealSec: 109.8,
      speedupFactor: 18,
      lanes: [
        {
          id: "abr",
          title: "ABR Sharded Archive (16 Shards)",
          badge: "WINNER · -57.3% vs HTTP CACHE",
          badgeCls: "badge-emerald",
          fillCls: "abr",
          restoreSec: 1.97,
          totalSec: 46.9,
          finalStatus: "DONE · 809 UP-TO-DATE / 0 EXECUTED (100% UTD)",
          sub: "1.97s WAN restore (24,434 files, 128.3 MB → 24.3 MB) + 44.9s Gradle",
          winner: true
        },
        {
          id: "pr",
          title: "ABR PR Merge + 1 Kotlin Edit",
          badge: "ANCESTOR_FALLBACK",
          badgeCls: "badge-cyan",
          fillCls: "pr",
          restoreSec: 2.58,
          totalSec: 79.1,
          finalStatus: "DONE · 793 UP-TO-DATE / 16 EXECUTED (98.0% UTD)",
          sub: "Synthetic PR merge commit; restored parent checkpoint & compiled 16 tasks",
          winner: false
        },
        {
          id: "clean",
          title: "Clean CI (setup-gradle@v6)",
          badge: "BASELINE",
          badgeCls: "badge-rose",
          fillCls: "clean",
          restoreSec: 0,
          totalSec: 106.6,
          finalStatus: "DONE · 608 EXECUTED",
          sub: "Fresh ubuntu-latest runner with warm setup-gradle@v6 dependencies",
          winner: false
        },
        {
          id: "http",
          title: "Warm GCS HttpBuildCache",
          badge: "NATIVE GRADLE CACHE",
          badgeCls: "badge-amber",
          fillCls: "http",
          restoreSec: 0,
          totalSec: 109.8,
          finalStatus: "DONE · 202 FROM-CACHE / 406 EXECUTED",
          sub: "406 non-cacheable packaging/lifecycle tasks + remote HTTP RTTs",
          winner: false
        }
      ]
    },
    jvm120: {
      meta: "120-Module JVM · assemble · 489 tasks · 14,757 files · 12x playback speed",
      maxRealSec: 67.0,
      speedupFactor: 12,
      lanes: [
        {
          id: "abr",
          title: "ABR Sharded Archive (16 Shards)",
          badge: "WINNER · 0.92s RESTORE",
          badgeCls: "badge-emerald",
          fillCls: "abr",
          restoreSec: 0.92,
          totalSec: 26.0,
          finalStatus: "DONE · 489 UP-TO-DATE / 0 EXECUTED (100% UTD)",
          sub: "0.92s sub-second WAN restore (14,757 files) + 25.1s Gradle",
          winner: true
        },
        {
          id: "pr",
          title: "ABR PR Merge + 1 Kotlin Edit",
          badge: "ANCESTOR_FALLBACK",
          badgeCls: "badge-cyan",
          fillCls: "pr",
          restoreSec: 2.74,
          totalSec: 31.0,
          finalStatus: "DONE · 479 UP-TO-DATE / 10 EXECUTED (98.0% UTD)",
          sub: "Synthetic GitHub PR merge commit; -53.6% vs clean CI",
          winner: false
        },
        {
          id: "http",
          title: "Warm GCS HttpBuildCache",
          badge: "NATIVE GRADLE CACHE",
          badgeCls: "badge-amber",
          fillCls: "http",
          restoreSec: 0,
          totalSec: 42.5,
          finalStatus: "DONE · 122 FROM-CACHE / 246 EXECUTED",
          sub: "Only Kotlin compile tasks cacheable; 246 packaging/JAR tasks still ran",
          winner: false
        },
        {
          id: "clean",
          title: "Clean CI (setup-gradle@v6)",
          badge: "BASELINE",
          badgeCls: "badge-rose",
          fillCls: "clean",
          restoreSec: 0,
          totalSec: 67.0,
          finalStatus: "DONE · 368 EXECUTED",
          sub: "Dependencies warm via setup-gradle@v6, --no-build-cache",
          winner: false
        }
      ]
    }
  };

  let raceRaf = null;
  let currentRaceKey = "nowinandroid";

  function buildRaceMarkup(key) {
    const ds = RACE_DATASETS[key] || RACE_DATASETS.nowinandroid;
    const metaEl = document.getElementById("race-meta");
    const lanesEl = document.getElementById("race-lanes");
    if (metaEl) metaEl.textContent = ds.meta;
    if (!lanesEl) return;
    lanesEl.innerHTML = ds.lanes
      .map(
        (l) => `
        <div class="race-lane" id="race-lane-${l.id}">
          <div class="race-lane-top">
            <div class="race-lane-title">
              <span>${l.title}</span>
              <span class="badge ${l.badgeCls}">${l.badge}</span>
            </div>
            <div class="race-lane-stats">
              <span class="race-phase" id="race-phase-${l.id}" style="color:var(--text-muted)">Ready</span>
              <span class="race-timer" id="race-timer-${l.id}">0.0 s</span>
            </div>
          </div>
          <div class="race-track">
            <div class="race-fill ${l.fillCls}" id="race-fill-${l.id}"></div>
          </div>
          <div class="race-lane-sub">
            <span>${l.sub}</span>
            <span>Target: <strong>${l.totalSec.toFixed(1)} s</strong></span>
          </div>
        </div>
      `
      )
      .join("");
  }

  function startRace(key) {
    if (raceRaf) cancelAnimationFrame(raceRaf);
    currentRaceKey = key || currentRaceKey;
    document.querySelectorAll(".race-tab").forEach((btn) => {
      btn.classList.toggle("active", btn.dataset.race === currentRaceKey);
    });
    buildRaceMarkup(currentRaceKey);
    const ds = RACE_DATASETS[currentRaceKey];
    const startTs = performance.now();

    function tick(now) {
      const elapsedSimSec = ((now - startTs) / 1000) * ds.speedupFactor;
      let allDone = true;
      ds.lanes.forEach((l) => {
        const cur = Math.min(elapsedSimSec, l.totalSec);
        const pct = Math.min(100, (cur / l.totalSec) * 100);
        const fill = document.getElementById(`race-fill-${l.id}`);
        const timer = document.getElementById(`race-timer-${l.id}`);
        const phase = document.getElementById(`race-phase-${l.id}`);
        const lane = document.getElementById(`race-lane-${l.id}`);
        if (fill) fill.style.width = `${pct.toFixed(1)}%`;
        if (timer) timer.textContent = `${cur.toFixed(1)} s`;

        if (elapsedSimSec >= l.totalSec) {
          if (phase) {
            phase.textContent = l.finalStatus;
            phase.style.color = l.winner ? "var(--emerald-bright)" : "var(--text)";
          }
          if (lane && l.winner) lane.classList.add("winner");
        } else {
          allDone = false;
          if (phase) {
            if (l.restoreSec > 0 && cur < l.restoreSec) {
              phase.textContent = "Restoring 16 shards via GCS Signed URL...";
              phase.style.color = "var(--cyan-bright)";
            } else {
              phase.textContent = "Executing Gradle task graph...";
              phase.style.color = "var(--text-muted)";
            }
          }
        }
      });
      if (!allDone) {
        raceRaf = requestAnimationFrame(tick);
      }
    }
    raceRaf = requestAnimationFrame(tick);
  }

  // ---------------------------------------------------------------------------
  // 4. Quickstart Guide + Animated Terminal Replay
  // ---------------------------------------------------------------------------
  const QUICKSTART_TABS = {
    gcp: {
      filename: "deploy-ephemeral-gcp.sh",
      code: `# 1. Provision ephemeral Cloud Run v2 + GCS bucket + Secret Manager + IAM :signBlob
./scripts/deploy-gcp.sh \\
  --project your-gcp-project \\
  --repo your-org/your-android-repo \\
  --env ci-prod \\
  --region us-central1 \\
  --oidc

# Direct GCS V4 Signed GET/PUT offload (>= 4 MiB) is enabled by default,
# bypassing Cloud Run's 32 MiB HTTP/1.1 request/response cap on large Android builds.

# 2. Tear down cleanly with zero orphaned buckets or services when done:
./scripts/teardown-gcp.sh \\
  --project your-gcp-project \\
  --repo your-org/your-android-repo \\
  --env ci-prod \\
  --region us-central1`
    },
    agent: {
      filename: "remote-agent-capture.sh",
      code: `# 1. Remote coding agent builds normally (pushing native HttpBuildCache optional)
./gradlew :app:assembleDemoDebug --build-cache

# 2. Quiesce Gradle daemon, auto-discover all included modules + build-logic + history,
#    pack into 16 size-balanced shards, stream large blobs straight to GCS, sign & bind HEAD
agent-build-reuse project-state capture \\
  --repo your-org/your-android-repo \\
  --namespace default \\
  --transport archive \\
  --profile incremental-experimental \\
  --quiesce \\
  --auto-discover-gradle \\
  --bundle-shards 16 \\
  --java-major 21 --java-vendor Temurin \\
  --os-family linux --os-arch amd64 \\
  --remote "$ABR_SERVER_URL" \\
  --publish-checkpoint \\
  --bind-commit HEAD`
    },
    ci: {
      filename: ".github/workflows/ci.yml",
      code: `jobs:
  build:
    runs-on: ubuntu-latest
    permissions:
      contents: read
      id-token: write   # Keyless RS256 GitHub OIDC (zero static CI read secret!)
    steps:
      - uses: actions/checkout@v7
        with:
          path: /tmp/abr-workspace/app
      - uses: actions/setup-java@v6
        with: { distribution: temurin, java-version: "21" }
      - uses: gradle/actions/setup-gradle@v6

      - name: Mint keyless GitHub Actions OIDC JWT
        id: oidc
        run: |
          JWT=$(curl -fsS -H "Authorization: bearer \${ACTIONS_ID_TOKEN_REQUEST_TOKEN}" \\
            "\${ACTIONS_ID_TOKEN_REQUEST_URL}&audience=agent-build-reuse" | jq -r .value)
          echo "::add-mask::$JWT" && echo "jwt=$JWT" >> "$GITHUB_OUTPUT"

      - name: Restore verified checkpoint (fail-open, prebuilt v0.1.2 CLI)
        uses: cdsap/agent-build-reuse/.github/actions/restore-checkpoint@main
        with:
          server-url: \${{ vars.ABR_SERVER_URL }}
          ci-read-token: \${{ steps.oidc.outputs.jwt }}
          signing-secret: \${{ secrets.ABR_SIGNING_SECRET }}
          working-directory: /tmp/abr-workspace/app
          cli-version: v0.1.2
          profile: incremental-experimental
          allow-experimental-history: "true"
          fallback-ancestors: "5"   # Supports GitHub PR merge commits!

      - name: Run Gradle (stacked on setup-gradle -> up to 99.6% UP-TO-DATE)
        working-directory: /tmp/abr-workspace/app
        run: ./gradlew :app:assembleDemoDebug --no-daemon`
    }
  };

  function selectQuickstartTab(key) {
    const item = QUICKSTART_TABS[key] || QUICKSTART_TABS.ci;
    document.querySelectorAll(".qs-tab").forEach((btn) => {
      btn.classList.toggle("active", btn.dataset.qs === key);
    });
    const fn = document.getElementById("qs-filename");
    const code = document.getElementById("qs-code");
    if (fn) fn.textContent = item.filename;
    if (code) code.textContent = item.code;
  }

  const TERMINAL_SCENES = {
    deploy: [
      { cls: "cmd", text: "$ ./scripts/deploy-gcp.sh --project cache-node --repo cdsap/agent-build-reuse --env nia1 --oidc" },
      { cls: "dim", text: "==> [1/3] Bootstrapping GCP APIs, GCS bucket, Artifact Registry & secrets via Terraform..." },
      { cls: "dim", text: "==> [2/3] Building & pushing pure-Go Cloud Run server image via Cloud Build..." },
      { cls: "dim", text: "==> [3/3] Deploying Cloud Run v2 (ABR_OIDC_ENABLED=true, ABR_SIGNER_SERVICE_ACCOUNT=...)..." },
      { cls: "ok", text: "Apply complete! Resources: 27 added, 0 changed, 0 destroyed." },
      { cls: "ok", text: "  GCS Bucket:            gs://abr-nia1-b9ec6b-cache (7-day TTL)" },
      { cls: "ok", text: "  Cloud Run Server URL:  https://abr-nia1-b9ec6b-64azcxqlyq-uc.a.run.app" },
      { cls: "cmd", text: "$ curl -fsS https://abr-nia1-b9ec6b-64azcxqlyq-uc.a.run.app/v1/health" },
      { cls: "ok", text: "{\"status\":\"ok\"}" }
    ],
    capture: [
      { cls: "cmd", text: "$ agent-build-reuse project-state capture --repo cdsap/agent-build-reuse \\" },
      { cls: "cmd", text: "    --transport archive --profile incremental-experimental --quiesce \\" },
      { cls: "cmd", text: "    --auto-discover-gradle --bundle-shards 16 --publish-checkpoint --bind-commit HEAD" },
      { cls: "dim", text: "Quiesced Gradle daemons before capture: stopped=true" },
      { cls: "dim", text: "Auto-discovered 37 build dirs (36 Android/Kotlin modules + build-logic) + 7 history roots" },
      { cls: "warn", text: "Shard 000 (71.4 MiB :app/build) -> POST /upload-url -> Direct GCS V4 Signed PUT" },
      { cls: "ok", text: "Captured 23 artifact(s) files=6533 uncompressed=205.2MB compressed=85.0MB durationMs=6565" },
      { cls: "ok", text: "Published checkpoint cp-83650553ea17c417 (HMAC-SHA256 signed)" },
      { cls: "ok", text: "Bound commit 2982e63cb691 (tree=83650553ea17) -> cp-83650553ea17c417" }
    ],
    restore: [
      { cls: "cmd", text: "$ agent-build-reuse restore --repo cdsap/agent-build-reuse --commit HEAD \\" },
      { cls: "cmd", text: "    --profile incremental-experimental --allow-experimental-history" },
      { cls: "dim", text: "Authenticated via keyless GitHub Actions RS256 OIDC JWT (CI_READ only; PUT -> 403)" },
      { cls: "dim", text: "Verified X-ABR-Signature (HMAC-SHA256) & SHA-256 on 23/23 artifacts (1 direct GCS 307)" },
      { cls: "ok", text: "CI restore: restored=true checkpoint=cp-83650553ea17c417 matchMode=EXACT_COMMIT artifacts=23 durationMs=3024" },
      { cls: "cmd", text: "$ ./gradlew :app:assembleDemoDebug --no-build-cache --no-daemon" },
      { cls: "ok", text: "BUILD SUCCESSFUL in 22s" },
      { cls: "ok", text: "551 actionable tasks: 2 executed, 549 up-to-date  (99.6% UP-TO-DATE!)" },
      { cls: "ok", text: "Total CI time: 25.8 s  (-82.9% vs 150.7 s clean, -25.0% vs 34.4 s warm HTTP cache)" }
    ],
    prmerge: [
      { cls: "cmd", text: "$ git log --oneline -n 2" },
      { cls: "dim", text: "a91f402 Synthetic GitHub PR merge commit (HEAD^2 edits SettingsViewModel.kt)" },
      { cls: "cmd", text: "$ agent-build-reuse restore --commit HEAD --fallback-ancestors 5 ..." },
      { cls: "warn", text: "Exact commit miss -> walking PR merge parent HEAD^2 -> matched 2982e63cb691" },
      { cls: "ok", text: "CI restore: restored=true matchMode=ANCESTOR_FALLBACK artifacts=23 durationMs=3734" },
      { cls: "cmd", text: "$ ./gradlew :app:assembleDemoDebug --no-build-cache --no-daemon" },
      { cls: "dim", text: "> Task :feature:settings:impl:compileDemoDebugKotlin (incremental)" },
      { cls: "ok", text: "BUILD SUCCESSFUL in 46s" },
      { cls: "ok", text: "551 actionable tasks: 19 executed, 532 up-to-date  (96.6% UP-TO-DATE, -66.4% vs clean)" }
    ]
  };

  let termTimers = [];

  function playTerminal(sceneKey) {
    termTimers.forEach((t) => clearTimeout(t));
    termTimers = [];
    const lines = TERMINAL_SCENES[sceneKey] || TERMINAL_SCENES.restore;
    document.querySelectorAll(".term-tab").forEach((btn) => {
      btn.classList.toggle("active", btn.dataset.term === sceneKey);
    });
    const body = document.getElementById("term-body");
    if (!body) return;
    body.innerHTML = "";
    lines.forEach((line, idx) => {
      const tid = setTimeout(() => {
        const div = document.createElement("div");
        div.className = `term-line ${line.cls}`;
        div.textContent = line.text;
        body.appendChild(div);
        if (idx === lines.length - 1) {
          const cur = document.createElement("span");
          cur.className = "cursor-blink";
          div.appendChild(cur);
        }
        body.scrollTop = body.scrollHeight;
      }, idx * 240);
      termTimers.push(tid);
    });
  }

  // ---------------------------------------------------------------------------
  // 5. KPI Count-Up + Scroll Reveal
  // ---------------------------------------------------------------------------
  function animateCounters() {
    document.querySelectorAll("[data-count]").forEach((el) => {
      const target = parseFloat(el.dataset.count);
      const decimals = parseInt(el.dataset.decimals || "0", 10);
      const suffix = el.dataset.suffix || "";
      const prefix = el.dataset.prefix || "";
      const duration = 900;
      const start = performance.now();
      function step(now) {
        const p = Math.min(1, (now - start) / duration);
        const eased = 1 - Math.pow(1 - p, 3);
        const val = target * eased;
        el.textContent = `${prefix}${val.toFixed(decimals)}${suffix}`;
        if (p < 1) requestAnimationFrame(step);
      }
      requestAnimationFrame(step);
    });
  }

  function initReveal() {
    const els = document.querySelectorAll(".reveal");
    if (!("IntersectionObserver" in window)) {
      els.forEach((e) => e.classList.add("visible"));
      return;
    }
    const obs = new IntersectionObserver(
      (entries) => {
        entries.forEach((e) => {
          if (e.isIntersecting) {
            e.target.classList.add("visible");
            obs.unobserve(e.target);
          }
        });
      },
      { threshold: 0.08 }
    );
    els.forEach((e) => obs.observe(e));
  }

  // ---------------------------------------------------------------------------
  // 6. Wire up listeners + expose window.abrDemo for shot-scraper storyboards
  // ---------------------------------------------------------------------------
  document.addEventListener("DOMContentLoaded", () => {
    document.querySelectorAll(".stage-pill").forEach((btn) => {
      btn.addEventListener("click", () => setPipelineStage(btn.dataset.stage));
    });
    document.querySelectorAll(".bench-tab").forEach((btn) => {
      btn.addEventListener("click", () => renderBenchmark(btn.dataset.bench));
    });
    document.querySelectorAll(".race-tab").forEach((btn) => {
      btn.addEventListener("click", () => startRace(btn.dataset.race));
    });
    const replayBtn = document.getElementById("race-replay-btn");
    if (replayBtn) {
      replayBtn.addEventListener("click", () => startRace(currentRaceKey));
    }
    document.querySelectorAll(".qs-tab").forEach((btn) => {
      btn.addEventListener("click", () => selectQuickstartTab(btn.dataset.qs));
    });
    document.querySelectorAll(".term-tab").forEach((btn) => {
      btn.addEventListener("click", () => playTerminal(btn.dataset.term));
    });
    const copyBtn = document.getElementById("qs-copy-btn");
    if (copyBtn) {
      copyBtn.addEventListener("click", () => {
        const text = document.getElementById("qs-code")?.textContent || "";
        if (navigator.clipboard) {
          navigator.clipboard.writeText(text).then(() => {
            copyBtn.textContent = "Copied!";
            setTimeout(() => (copyBtn.textContent = "Copy"), 1500);
          });
        }
      });
    }

    animateCounters();
    initReveal();
    setPipelineStage("agent");
    renderBenchmark("nowinandroid");
    startRace("nowinandroid");
    selectQuickstartTab("ci");
    playTerminal("restore");

    window.abrDemo = {
      setPipelineStage,
      renderBenchmark,
      startRace,
      selectQuickstartTab,
      playTerminal
    };
  });
})();
