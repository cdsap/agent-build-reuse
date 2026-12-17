(() => {
  "use strict";

  // ---------------------------------------------------------------------------
  // 1. Architecture stage highlighting
  // ---------------------------------------------------------------------------
  const STAGE_NODE_MAP = {
    agent: ["node-agent"],
    gcp: ["node-gcp", "node-gcs"],
    ci: ["node-ci"],
    pr: ["node-ci", "node-gcp"]
  };

  function setPipelineStage(stageKey) {
    const activeIds = STAGE_NODE_MAP[stageKey] || STAGE_NODE_MAP.agent;
    document.querySelectorAll(".stage-col").forEach((btn) => {
      btn.classList.toggle("active", btn.dataset.stage === stageKey);
    });
    document.querySelectorAll(".arch-node").forEach((node) => {
      node.classList.toggle("active", activeIds.includes(node.id));
    });
  }

  // ---------------------------------------------------------------------------
  // 2. Hero Live Build Timeline (calibrated seconds axis + scrubbing playhead)
  // ---------------------------------------------------------------------------
  const RACE_DATASETS = {
    nowinandroid: {
      meta: "Exact commit · android/nowinandroid · :app:assembleDemoDebug · 551 tasks",
      axisMax: 150,
      ticks: ["0s", "30s", "60s", "90s", "120s", "150s"],
      speedupFactor: 24,
      lanes: [
        {
          id: "abr",
          title: "ABR Keyless OIDC Restore",
          tag: "5.8× vs clean · -16.8% vs local",
          tagCls: "tag-pine",
          cls: "abr",
          restoreSec: 3.02,
          totalSec: 25.8,
          finalStatus: "549 UP-TO-DATE · 2 EX",
          sub: "3.02s direct GCS restore + 22.8s Gradle (84.9 MiB)",
          winner: true
        },
        {
          id: "local",
          title: "Warm setup-gradle@v6 Local Cache",
          tag: "CI-to-CI · 317 FROM-CACHE",
          tagCls: "tag-slate",
          cls: "local",
          restoreSec: 3.22,
          totalSec: 31.0,
          finalStatus: "317 FC · 234 EX",
          sub: "3.22s GH Cache restore (207 MB) + 27.8s Gradle",
          winner: false
        },
        {
          id: "http",
          title: "Warm Remote GCS HttpBuildCache",
          tag: "Remote · 317 FROM-CACHE",
          tagCls: "tag-ochre",
          cls: "http",
          restoreSec: 0,
          totalSec: 34.4,
          finalStatus: "317 FC · 234 EX",
          sub: "234 non-cacheable Android tasks + WAN GETs",
          winner: false
        },
        {
          id: "clean",
          title: "Clean CI (setup-gradle@v6)",
          tag: "Baseline",
          tagCls: "tag-rust",
          cls: "clean",
          restoreSec: 0,
          totalSec: 150.7,
          finalStatus: "551 EX · 0 UTD",
          sub: "Warm dependency cache, --no-build-cache",
          winner: false
        }
      ]
    },
    jvm200: {
      meta: "Exact commit · 200-Module JVM · assemble · 809 tasks · 24,434 files",
      axisMax: 110,
      ticks: ["0s", "22s", "44s", "66s", "88s", "110s"],
      speedupFactor: 19,
      lanes: [
        {
          id: "abr",
          title: "ABR Sharded Archive (16 shards)",
          tag: "-57.3% vs HTTP cache",
          tagCls: "tag-pine",
          cls: "abr",
          restoreSec: 1.97,
          totalSec: 46.9,
          finalStatus: "809 UP-TO-DATE · 0 EX",
          sub: "1.97s WAN restore (128.3 MB → 24.3 MB)",
          winner: true
        },
        {
          id: "clean",
          title: "Clean CI (setup-gradle@v6)",
          tag: "Baseline",
          tagCls: "tag-rust",
          cls: "clean",
          restoreSec: 0,
          totalSec: 106.6,
          finalStatus: "608 EX · 201 UTD",
          sub: "Fresh ubuntu-latest runner, --no-build-cache",
          winner: false
        },
        {
          id: "http",
          title: "Warm GCS HttpBuildCache",
          tag: "202 FROM-CACHE",
          tagCls: "tag-ochre",
          cls: "http",
          restoreSec: 0,
          totalSec: 109.8,
          finalStatus: "202 FC · 406 EX",
          sub: "406 non-cacheable tasks + remote RTTs",
          winner: false
        }
      ]
    },
    jvm120: {
      meta: "Exact commit · 120-Module JVM · assemble · 489 tasks · 14,757 files",
      axisMax: 70,
      ticks: ["0s", "14s", "28s", "42s", "56s", "70s"],
      speedupFactor: 13,
      lanes: [
        {
          id: "abr",
          title: "ABR Sharded Archive (16 shards)",
          tag: "0.92s restore · -38.7% vs cache",
          tagCls: "tag-pine",
          cls: "abr",
          restoreSec: 0.92,
          totalSec: 26.0,
          finalStatus: "489 UP-TO-DATE · 0 EX",
          sub: "0.92s WAN restore + 25.1s Gradle",
          winner: true
        },
        {
          id: "http",
          title: "Warm GCS HttpBuildCache",
          tag: "122 FROM-CACHE",
          tagCls: "tag-ochre",
          cls: "http",
          restoreSec: 0,
          totalSec: 42.5,
          finalStatus: "122 FC · 246 EX",
          sub: "246 packaging/JAR tasks still executed",
          winner: false
        },
        {
          id: "clean",
          title: "Clean CI (setup-gradle@v6)",
          tag: "Baseline",
          tagCls: "tag-rust",
          cls: "clean",
          restoreSec: 0,
          totalSec: 67.0,
          finalStatus: "368 EX · 121 UTD",
          sub: "Warm setup-gradle@v6 deps, --no-build-cache",
          winner: false
        }
      ]
    },
    swiftpm: {
      meta: "Live macos-latest · swiftlang/swift-syntax (603.0.0) · Swift 6.3.3 · 237 compiles",
      axisMax: 155,
      ticks: ["0s", "30s", "60s", "90s", "120s", "150s"],
      speedupFactor: 26,
      buildVerb: "running swift build…",
      lanes: [
        {
          id: "abr-pr",
          title: "ABR +1 Swift Edit (ANCESTOR_FALLBACK)",
          tag: "8.7× faster · 7 / 237 compiles",
          tagCls: "tag-pine",
          cls: "abr",
          restoreSec: 8.08,
          totalSec: 17.46,
          finalStatus: "7 compiled · 230 skipped",
          sub: "8.08s restore + 9.38s incremental build (4.86s compile)",
          winner: true
        },
        {
          id: "abr",
          title: "ABR Exact-Commit Restore (llbuild)",
          tag: "4.3× faster · 3 / 237 compiles",
          tagCls: "tag-pine",
          cls: "abr",
          restoreSec: 11.28,
          totalSec: 35.01,
          finalStatus: "3 compiled · 234 skipped",
          sub: "11.28s restore (110.6 MB) + 23.73s build (6.52s compile)",
          winner: true
        },
        {
          id: "naive",
          title: "Naive Cache (tar / actions/cache, no mtime norm)",
          tag: "0% saved · 240 compiles",
          tagCls: "tag-ochre",
          cls: "http",
          restoreSec: 2.21,
          totalSec: 108.26,
          finalStatus: "240 compiled · 0 skipped",
          sub: "git clone mtimes invalidated llbuild → full recompile",
          winner: false
        },
        {
          id: "clean",
          title: "Clean CI (fresh macos-latest VM)",
          tag: "Baseline",
          tagCls: "tag-rust",
          cls: "clean",
          restoreSec: 0,
          totalSec: 151.8,
          finalStatus: "237 compiled · 0 skipped",
          sub: "Full swiftlang/swift-syntax compile from scratch",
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
    const ticksEl = document.getElementById("tw-axis-ticks");
    if (metaEl) metaEl.textContent = ds.meta;
    if (ticksEl) ticksEl.innerHTML = ds.ticks.map((t) => `<span>${t}</span>`).join("");
    if (!lanesEl) return;

    lanesEl.innerHTML = ds.lanes
      .map(
        (l) => `
        <div class="tw-lane">
          <div class="tw-lane-head">
            <div class="tw-lane-name">
              <span>${l.title}</span>
              <span class="tw-lane-tag ${l.winner ? "is-win" : ""}">${l.tag}</span>
            </div>
            <span class="tw-lane-time" id="tw-time-${l.id}">0.0 s</span>
          </div>
          <div class="tw-track">
            <div class="tw-bar-restore" id="tw-res-${l.id}"></div>
            <div class="tw-bar-main ${l.cls}" id="tw-main-${l.id}"></div>
          </div>
          <div class="tw-lane-sub">
            <span>${l.sub}</span>
            <span class="tw-lane-status" id="tw-stat-${l.id}">running…</span>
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
    const maxSec = Math.max(...ds.lanes.map((l) => l.totalSec));
    const playhead = document.getElementById("tw-playhead");
    const playheadLabel = document.getElementById("tw-playhead-label");

    function tick(now) {
      const simSec = Math.min(maxSec, ((now - startTs) / 1000) * ds.speedupFactor);
      const headPct = Math.min(100, (simSec / ds.axisMax) * 100);
      if (playhead) playhead.style.left = `${headPct.toFixed(2)}%`;
      if (playheadLabel) playheadLabel.textContent = `${simSec.toFixed(1)}s`;

      ds.lanes.forEach((l) => {
        const cur = Math.min(simSec, l.totalSec);
        const resCur = Math.min(cur, l.restoreSec);
        const mainCur = Math.max(0, cur - l.restoreSec);

        const resPct = (resCur / ds.axisMax) * 100;
        const mainPct = (mainCur / ds.axisMax) * 100;

        const resEl = document.getElementById(`tw-res-${l.id}`);
        const mainEl = document.getElementById(`tw-main-${l.id}`);
        const timeEl = document.getElementById(`tw-time-${l.id}`);
        const statEl = document.getElementById(`tw-stat-${l.id}`);

        if (resEl) resEl.style.width = `${resPct.toFixed(2)}%`;
        if (mainEl) mainEl.style.width = `${mainPct.toFixed(2)}%`;
        if (timeEl) timeEl.textContent = `${cur.toFixed(1)} s`;

        if (statEl) {
          if (simSec >= l.totalSec) {
            statEl.textContent = l.finalStatus;
            statEl.className = l.winner ? "tw-lane-status done-win" : "tw-lane-status";
          } else if (l.restoreSec > 0 && cur < l.restoreSec) {
            statEl.textContent = l.id === "local" ? "restoring cache…" : "restoring shards…";
          } else {
            statEl.textContent = ds.buildVerb || "running Gradle…";
          }
        }
      });

      if (simSec < maxSec) {
        raceRaf = requestAnimationFrame(tick);
      }
    }
    raceRaf = requestAnimationFrame(tick);
  }

  // ---------------------------------------------------------------------------
  // 3. Benchmark Explorer (exact verified runs)
  // ---------------------------------------------------------------------------
  const BENCHMARKS = {
    nowinandroid: {
      name: "android/nowinandroid (:app:assembleDemoDebug)",
      subtitle:
        "36 included Android/Kotlin modules + build-logic · Compose, Hilt, KSP, Room, Protobuf, AGP · Gradle 9.7.1 with native CC & Isolated Projects · 551 actionable tasks.",
      runId: "49281471544",
      runUrl: "https://github.com/cdsap/agent-build-reuse/actions/runs/49281471544",
      maxSeconds: 155,
      bars: [
        { label: "Clean CI (setup-gradle@v6, --no-build-cache)", total: 150.7, restore: 0, cls: "c-clean", val: "150.7 s · baseline" },
        { label: "Warm Remote GCS HttpBuildCache (setup-gradle@v6)", total: 34.4, restore: 0, cls: "c-http", val: "34.4 s · -77.2%" },
        { label: "Warm setup-gradle@v6 Local Build Cache (GH Cache)", total: 31.0, restore: 3.22, cls: "c-local", val: "31.0 s · 3.22s restore + 27.8s Gradle" },
        { label: "ABR Keyless OIDC Sharded Restore (v0.1.2, 16 shards)", total: 25.8, restore: 3.02, cls: "c-abr", val: "25.8 s · -16.8% vs local / -25.0% vs remote" }
      ],
      tasks: [
        { label: "Clean CI (exact commit)", ex: 551, fc: 0, utd: 0 },
        { label: "Warm Remote HTTP Cache (exact commit)", ex: 234, fc: 317, utd: 0 },
        { label: "Warm setup-gradle Local Cache (exact commit)", ex: 234, fc: 317, utd: 0 },
        { label: "ABR Exact Restore (exact commit)", ex: 2, fc: 0, utd: 549 }
      ],
      prNote: {
        label: "Separate Workload · PR Merge + 1 Kotlin Edit (Apples-to-Apples)",
        desc: "Mutates <code>SettingsViewModel.kt</code> on a synthetic GitHub PR merge commit. <strong>ABR</strong> (<code>ANCESTOR_FALLBACK</code>) finishes in <strong>50.6 s</strong> (<code>19 EX / 532 UTD</code>) vs <strong>59.1 s</strong> (<code>4.11 s</code> GH Cache restore + <code>55.0 s</code> Gradle, <code>244 EX / 307 FC</code>) with <code>setup-gradle@v6</code> local build cache (<a href=\"https://github.com/cdsap/agent-build-reuse/actions/runs/49445692942\" target=\"_blank\" rel=\"noopener\">Run #49445692942 ↗</a>).",
        stats: [
          { val: "50.6 s", sub: "ABR vs 59.1 s local (-14.5%)" },
          { val: "3.73 s", sub: "WAN restore" },
          { val: "532 / 551", sub: "UP-TO-DATE (96.6%)" }
        ]
      },
      facts: [
        "<strong>Why ABR beats BOTH Remote HTTP Cache (-25.0%) and Local setup-gradle Cache (-16.8%):</strong> Both caches hit the exact same <strong>317/551</strong> cacheable tasks and still execute <strong>234 non-cacheable Android tasks</strong> (resource merging, DEX, JAR packaging). ABR turns <strong>549 / 551 (99.6%) UP-TO-DATE</strong>.",
        "<strong>Only 2 tasks ran on exact commit:</strong> <code>:app:validateSigningDemoDebug</code> and <code>:app:packageDemoDebug</code> (signing with the runner's fresh <code>debug.keystore</code>).",
        "<strong>Direct GCS V4 Signed URL offload:</strong> The <strong>71.4 MiB</strong> <code>:app/build</code> shard bypassed Cloud Run on upload and download (<code>directUploadUrls=1</code>, <code>directRedirects=1</code>) in <strong>3.02 s</strong>.",
        "<strong>Smaller footprint &amp; external agent reach:</strong> <strong>84.9 MiB</strong> in GCS vs <strong>107.95 MiB</strong> (GCS HTTP cache) and <strong>207 MB</strong> (2,300 entries in GitHub Actions Cache, CI-to-CI only; <a href=\"https://github.com/cdsap/agent-build-reuse/actions/runs/49445692942\" target=\"_blank\" rel=\"noopener\">Run #49445692942</a>)."
      ]
    },
    jvm200: {
      name: "200-Module JVM (cdsap/ProjectGenerator v0.7.3)",
      subtitle:
        "202 module directories · 24,434 output files (128.3 MB → 24.3 MB compressed) · 809 Gradle tasks · Gradle 9.7.1, Temurin JDK 23, setup-gradle@v6.",
      runId: "49189187193",
      runUrl: "https://github.com/cdsap/agent-build-reuse/actions/runs/49189187193",
      maxSeconds: 125,
      bars: [
        { label: "Clean CI (setup-gradle@v6, --no-build-cache)", total: 106.6, restore: 0, cls: "c-clean", val: "106.6 s · baseline" },
        { label: "Warm GCS HttpBuildCache (setup-gradle@v6)", total: 109.8, restore: 0, cls: "c-http", val: "109.8 s · 406 EX / 202 FC" },
        { label: "ABR Sharded Archive (16 shards, keyless OIDC)", total: 46.9, restore: 1.97, cls: "c-abr", val: "46.9 s · -56.0% / -57.3% vs HTTP" },
        { label: "ABR Batched Gzip CAS (11,093 unique blobs)", total: 77.9, restore: 10.6, cls: "c-pr", val: "77.9 s · -36.6% (1.73 s dedup)" }
      ],
      tasks: [
        { label: "Clean CI (exact commit)", ex: 608, fc: 0, utd: 201 },
        { label: "Warm HTTP Cache (exact commit)", ex: 406, fc: 202, utd: 201 },
        { label: "ABR Exact Restore (exact commit)", ex: 0, fc: 0, utd: 809 }
      ],
      prNote: {
        label: "Separate Workload · PR Merge + 1 Kotlin Edit (ANCESTOR_FALLBACK)",
        desc: "Reported separately from the unchanged-commit comparison above. Mutates 1 Kotlin file on a synthetic GitHub PR merge commit, restores the parent 200-module checkpoint via <code>HEAD^2</code>, and incrementally compiles 16 tasks.",
        stats: [
          { val: "79.1 s", sub: "total (-25.8% vs clean)" },
          { val: "2.58 s", sub: "WAN restore" },
          { val: "793 / 809", sub: "UP-TO-DATE (98.0%)" }
        ]
      },
      facts: [
        "<strong>Sub-2-second WAN restore at 200 modules:</strong> All 202 build directories (24,434 files, 128.3 MB) restored over WAN via keyless OIDC in <strong>1.97 s</strong>.",
        "<strong>0 executed tasks (0 EX / 809 UTD):</strong> Cut total CI wall-clock time by <strong>56.0% vs Clean</strong> and <strong>57.3% vs Warm GCS HttpBuildCache</strong>.",
        "<strong>Cross-run CAS deduplication:</strong> 24,434 files collapsed to 11,093 unique blobs with <strong>3,229 cross-run dedup hits</strong> and <strong>1.73 s</strong> 2nd capture."
      ]
    },
    jvm120: {
      name: "120-Module JVM (cdsap/ProjectGenerator v0.7.3)",
      subtitle:
        "122 module directories · 14,757 output files (77.3 MB → 14.5 MB compressed) · 489 Gradle tasks · Gradle 9.7.1, Temurin JDK 23, setup-gradle@v6.",
      runId: "49187575591",
      runUrl: "https://github.com/cdsap/agent-build-reuse/actions/runs/49187575591",
      maxSeconds: 80,
      bars: [
        { label: "Clean CI (setup-gradle@v6, --no-build-cache)", total: 67.0, restore: 0, cls: "c-clean", val: "67.0 s · baseline" },
        { label: "Warm GCS HttpBuildCache (setup-gradle@v6)", total: 42.5, restore: 0, cls: "c-http", val: "42.5 s · -36.6%" },
        { label: "ABR Sharded Archive (16 shards, keyless OIDC)", total: 26.0, restore: 0.92, cls: "c-abr", val: "26.0 s · -61.1% / -38.7% vs HTTP" },
        { label: "ABR Batched Gzip CAS (28 PUT / 27 GET)", total: 52.3, restore: 6.35, cls: "c-pr", val: "52.3 s · -32.2% (0.85 s dedup)" }
      ],
      tasks: [
        { label: "Clean CI (exact commit)", ex: 368, fc: 0, utd: 121 },
        { label: "Warm HTTP Cache (exact commit)", ex: 246, fc: 122, utd: 121 },
        { label: "ABR Exact Restore (exact commit)", ex: 0, fc: 0, utd: 489 }
      ],
      prNote: {
        label: "Separate Workload · PR Merge + 1 Kotlin Edit (ANCESTOR_FALLBACK)",
        desc: "Reported separately from the unchanged-commit comparison above. Mutates 1 Kotlin file on a synthetic GitHub PR merge commit, restores the parent 120-module checkpoint via <code>HEAD^2</code>, and compiles only 10 tasks.",
        stats: [
          { val: "31.0 s", sub: "total (-53.6% vs clean)" },
          { val: "2.74 s", sub: "WAN restore" },
          { val: "479 / 489", sub: "UP-TO-DATE (98.0%)" }
        ]
      },
      facts: [
        "<strong>Sub-second WAN restore (922 ms):</strong> Packing 122 modules into 16 balanced shards + same-FS atomic rename cut WAN restore from <code>2.54 s</code> → <strong>0.92 s</strong> (2.75× faster).",
        "<strong>Beats Warm HTTP Cache by 38.7%:</strong> <strong>26.0 s</strong> total vs <strong>42.5 s</strong> warm HTTP cache and <strong>67.0 s</strong> clean CI.",
        "<strong>PR merge incremental rebuild in 31.0 s:</strong> Only <strong>10 of 489 tasks</strong> compiled incrementally after a single Kotlin file edit."
      ]
    },
    xcode: {
      name: "Real-World Xcode 26.6 & SwiftPM 6.3.3 (Live macos-latest)",
      subtitle:
        "12 fresh macos-26-arm64 VMs (Run #49696391201) across swiftlang/swift-syntax (603.0.0), airbnb/lottie-ios (4.6.1 iOS Simulator), nicklockwood/SwiftFormat (0.64.8), and a 100-module Swift scale app.",
      runId: "49696391201",
      runUrl: "https://github.com/cdsap/agent-build-reuse/actions/runs/49696391201",
      maxSeconds: 155,
      bars: [
        { label: "swift-syntax (603.0.0) · Clean CI (237 compiles)", total: 151.8, restore: 0, cls: "c-clean", val: "151.8 s · baseline" },
        { label: "swift-syntax · Naive Cache (no mtime norm · 240 compiles)", total: 108.3, restore: 2.21, cls: "c-http", val: "108.3 s · 0% compile reuse" },
        { label: "swift-syntax · ABR Exact Restore (3 / 237 compiles)", total: 35.0, restore: 11.28, cls: "c-abr", val: "35.0 s · 4.3× faster (-76.9%)" },
        { label: "swift-syntax · ABR +1 Swift Edit (7 / 237 compiles)", total: 17.5, restore: 8.08, cls: "c-abr", val: "17.5 s · 8.7× faster (-88.5%)" },
        { label: "100-Module Swift (1,200 files) · Clean vs ABR Exact (0/569)", total: 14.5, restore: 3.86, cls: "c-abr", val: "14.5 s vs 39.9 s clean (2.8× · 11.4 s +1 edit)" }
      ],
      tasks: [
        { label: "swift-syntax · Naive Cache (0% saved)", ex: 240, fc: 0, utd: 0 },
        { label: "swift-syntax · ABR Exact (3 / 237)", ex: 3, fc: 0, utd: 234 },
        { label: "airbnb/lottie-ios (iOS Sim) · ABR Exact (3 / 604)", ex: 3, fc: 0, utd: 601 },
        { label: "SwiftFormat.xcodeproj · ABR Exact (2 / 206)", ex: 2, fc: 0, utd: 204 },
        { label: "100-Module Swift · ABR Exact (0 / 569)", ex: 0, fc: 0, utd: 569 }
      ],
      prNote: {
        label: "Real-World iOS & macOS Xcode Projects · Naive Cache vs ABR (Run #49696391201)",
        desc: "Without Git <code>mtime</code> normalization, naive <code>actions/cache</code> tar restores suffered <strong>0% compile reuse</strong> across all 3 real-world repos (<code>240</code> compiles on <code>swift-syntax</code>, <code>604/604</code> on <code>lottie-ios</code>, <code>206/206</code> on <code>SwiftFormat</code>). With ABR, <code>SwiftFormat</code> <code>SwiftCompile</code> CPU dropped <strong>105.5 s → 0.0 s</strong> exact (<strong>4.2 s</strong> on +1 edit) and <code>lottie-ios</code> iOS Simulator skipped <strong>99.5%</strong> of compiles (<a href=\"https://github.com/cdsap/agent-build-reuse/actions/runs/49696391201\" target=\"_blank\" rel=\"noopener\">Run #49696391201 ↗</a>).",
        stats: [
          { val: "4.3× / 8.7×", sub: "swift-syntax exact / +1 edit" },
          { val: "99.5%", sub: "lottie-ios iOS Sim skipped" },
          { val: "105s → 0s", sub: "SwiftFormat SwiftCompile CPU" }
        ]
      },
      facts: [
        "<strong>Why plain <code>actions/cache</code> fails <code>llbuild</code>:</strong> Fresh <code>git clone</code> timestamps make every <code>.swift</code> file look newer than <code>build.db</code>, forcing <code>100%</code> recompilation on <code>swift-syntax</code>, <code>lottie-ios</code>, and <code>SwiftFormat</code>. <code>agent-build-reuse</code> normalizes Git source mtimes and preserves output mtimes, <code>+x</code> bits, and relative symlinks.",
        "<strong>Stacked ABR + Xcode 26 Compilation Cache (v0.5.0, Run #49761615612):</strong> With 16 file-level shards, smart <code>zip.Store</code> compression, parallel <code>NormalizeGitMtimes</code> (<code>-14%</code> to <code>-29%</code> restore time), pruned <code>SourcePackages/repositories/</code> (<code>-28%</code> size), and <code>--include-compilation-cache</code>, <code>airbnb/lottie-ios</code> hit <strong>34.2 s</strong> total (<strong>25.0 s</strong> <code>xcodebuild</code>, <strong>3/604</strong> compiles) — <strong>beating standalone Xcode 26 Compilation Cache (37.3 s / 36.3 s build)</strong> on the exact same VM (<code>2.16×</code> vs 73.9 s clean).",
        "<strong>100-Module Swift Scale (1,200 files):</strong> Restored 8,373 files in <strong>3.86 s</strong> for <strong>0 / 569 compiles</strong> (<strong>14.5 s</strong> exact, <strong>11.4 s</strong> +1 edit vs <strong>39.9 s</strong> clean and <strong>34.4 s</strong> naive cache)."
      ]
    },
    rust: {
      name: "Rust Cargo vs Warm sccache 0.10.0",
      subtitle: "Same ubuntu-latest VM per project; local archive transport. Warm sccache: 100% hits; restore + build totals. Separate +1 edit workload.",
      runId: "49785351869",
      runUrl: "https://github.com/cdsap/agent-build-reuse/actions/runs/49785351869",
      maxSeconds: 55,
      bars: [
        { label: "fd · Clean cargo build", total: 52.61, restore: 0, cls: "c-clean", val: "52.61 s" },
        { label: "fd · Warm sccache (100% hits)", total: 36.53, restore: 0, cls: "c-http", val: "36.53 s" },
        { label: "fd · ABR Exact (0/64 crates)", total: 3.04, restore: 1.92, cls: "c-abr", val: "3.04 s" },
        { label: "fd · ABR +1 Edit (1/64 crate)", total: 2.7, restore: 0, cls: "c-pr", val: "2.70 s" },
        { label: "ripgrep · Clean cargo build", total: 7.78, restore: 0, cls: "c-clean", val: "7.78 s" },
        { label: "ripgrep · Warm sccache (100% hits)", total: 2.88, restore: 0, cls: "c-http", val: "2.88 s" },
        { label: "ripgrep · ABR Exact (0/33 crates)", total: 0.97, restore: 0.824, cls: "c-abr", val: "0.97 s" },
        { label: "ripgrep · ABR +1 Edit (3/33 crates)", total: 2.32, restore: 0, cls: "c-pr", val: "2.32 s" }
      ],
      tasks: [
        { label: "ripgrep · ABR Exact", ex: 0, fc: 0, utd: 33 },
        { label: "fd · ABR Exact", ex: 0, fc: 0, utd: 64 }
      ],
      facts: [
        "<strong>ripgrep 14.1.1:</strong> 0.97 s exact vs 2.88 s warm sccache; 824 ms restore + 145 ms build. Naive cache: 3.37 s.",
        "<strong>fd v10.2.0:</strong> 3.04 s exact vs 36.53 s warm sccache; 1.92 s restore + 1.12 s build. Naive cache: 3.00 s, slightly faster than ABR exact in this run.",
        "<strong>Coverage:</strong> sccache has 100% hits with CARGO_INCREMENTAL=0, but records 10 non-cacheable calls for ripgrep and 17 for fd. These local archive measurements do not include a WAN upload/download."
      ]
    },
    ninja: {
      name: "CMake/Ninja vs Warm ccache 4.12.3",
      subtitle: "Same ubuntu-latest VM per project; local archive transport. Warm ccache: 100% hits; restore + build totals. Separate +1 edit workload.",
      runId: "49785359402",
      runUrl: "https://github.com/cdsap/agent-build-reuse/actions/runs/49785359402",
      maxSeconds: 85,
      bars: [
        { label: "fmt · Clean cmake + ninja", total: 81.56, restore: 0, cls: "c-clean", val: "81.56 s" },
        { label: "fmt · Warm ccache (100% hits)", total: 1.16, restore: 0, cls: "c-http", val: "1.16 s" },
        { label: "fmt · ABR Exact (0/75 actions)", total: 0.22, restore: 0.2, cls: "c-abr", val: "0.22 s" },
        { label: "fmt · ABR +1 C++ Edit (21/75 actions)", total: 4.11, restore: 0, cls: "c-pr", val: "4.11 s" },
        { label: "zstd · Clean cmake + ninja", total: 40.48, restore: 0, cls: "c-clean", val: "40.48 s" },
        { label: "zstd · Warm ccache (100% hits)", total: 1.57, restore: 0, cls: "c-http", val: "1.57 s" },
        { label: "zstd · ABR Exact", total: 0.28, restore: 0.258, cls: "c-abr", val: "0.28 s" },
        { label: "zstd · ABR +1 C Edit (12/105 actions)", total: 1.29, restore: 0, cls: "c-pr", val: "1.29 s" }
      ],
      tasks: [
        { label: "fmt · ABR Exact", ex: 0, fc: 0, utd: 75 },
        { label: "fmt · ABR +1 Edit", ex: 21, fc: 0, utd: 54 },
        { label: "zstd · ABR +1 Edit", ex: 12, fc: 0, utd: 93 }
      ],
      facts: [
        "<strong>fmt 11.1.4:</strong> 200 ms restore + 16 ms ninja; warm ccache totals 1.16 s. Naive cache: 80.45 s with no compile reuse.",
        "<strong>zstd v1.5.7:</strong> 258 ms restore + 24 ms ninja; warm ccache totals 1.57 s. Naive cache: 41.20 s with no compile reuse.",
        "<strong>Scope:</strong> ABR restores configured trees and linked outputs; these same-VM local timings are not cloud transfer benchmarks."
      ]
    },
    evidence: {
      name: "Ed25519 Signed Test-Evidence & Composite Actions",
      subtitle: "Gradle TestKit benchmark on ubuntu-latest; eight real integration suites. Export + Gradle totals, with task-cache push disabled.",
      runId: "49789521165",
      runUrl: "https://github.com/cdsap/agent-build-reuse/actions/runs/49789521165",
      maxSeconds: 52,
      bars: [
        { label: ":gradle-integration:test · Full test run", total: 49.42, restore: 0, cls: "c-clean", val: "49.42 s" },
        { label: ":gradle-integration:test · Verify/export + skip", total: 13.53, restore: 0.065, cls: "c-abr", val: "13.53 s" }
      ],
      tasks: [],
      facts: [
        "<strong>8/8 TestKit suites skipped:</strong> 49.42 s full run → 13.53 s (65 ms verify/export + 13.46 s Gradle), 3.7× faster. Verification uses ed25519-pub: with disableTaskCachePush=true.",
        "<strong>Composite actions E2E:</strong> publish-checkpoint → restore-checkpoint restored zstd in 216 ms, followed by 25 ms ninja and a successful zstd --version; CI holds only the public verification key.",
        "<strong>Apple evidence:</strong> SwiftPM executed 0 tests after signed export-apple-skip-args verification in <a href=\"https://github.com/cdsap/agent-build-reuse/actions/runs/49709689547\" target=\"_blank\" rel=\"noopener\">Run #49709689547</a>. This is a separate workload, not a timing comparison with Gradle."
      ]
    },
    compression: {
      name: "Archive Compression A/B · auto / fast / none",
      subtitle: "Same ubuntu-latest VM, local Cargo target trees, 16 file-level shards. Chart shows restore only; capture time and payload tradeoffs below.",
      runId: "49785351869",
      runUrl: "https://github.com/cdsap/agent-build-reuse/actions/runs/49785351869",
      maxSeconds: 1.7,
      bars: [
        { label: "ripgrep · auto restore", total: 0.65, restore: 0, cls: "c-abr", val: "0.65 s" },
        { label: "ripgrep · fast restore", total: 0.63, restore: 0, cls: "c-http", val: "0.63 s" },
        { label: "ripgrep · none restore", total: 0.25, restore: 0, cls: "c-pr", val: "0.25 s" },
        { label: "fd · auto restore", total: 1.55, restore: 0, cls: "c-abr", val: "1.55 s" },
        { label: "fd · fast restore", total: 1.54, restore: 0, cls: "c-http", val: "1.54 s" },
        { label: "fd · none restore", total: 0.97, restore: 0, cls: "c-pr", val: "0.97 s" }
      ],
      tasks: [],
      facts: [
        "<strong>ripgrep (261.3 MB input):</strong> auto: 79.3 MB, 0.91 s capture / 0.65 s restore; fast: 79.3 MB, 0.98 s / 0.63 s; none: 261.4 MB, 0.41 s / 0.25 s.",
        "<strong>fd (746.7 MB input):</strong> auto: 223.2 MB, 2.22 s capture / 1.55 s restore; fast: 223.2 MB, 2.26 s / 1.54 s; none: 747.2 MB, 1.30 s / 0.97 s.",
        "<strong>Tradeoff:</strong> none saves local CPU at about 3.3× the bytes; these measurements do not establish a WAN win. auto remains the default and skips Deflate for already compressed file types."
      ]
    },
    evolution: {
      name: "CAS & Restore Scale Engineering (Round 2 → Round 5)",
      subtitle:
        "Measured live WAN improvements on Cloud Run v2 + GCS from sequential HTTP to worker pools, HTTP/2 pooling, binary+gzip CAS batching, sharded bundles, and presence caching.",
      runId: "49188353845",
      runUrl: "https://github.com/cdsap/agent-build-reuse/actions/runs/49188353845",
      maxSeconds: 70,
      bars: [
        { label: "Round 2 · Sequential CAS Capture (507 blobs)", total: 68.4, restore: 0, cls: "c-clean", val: "68.4 s · sequential" },
        { label: "Round 3 · 16-Worker Concurrent CAS (507 blobs)", total: 6.4, restore: 0, cls: "c-http", val: "6.4 s · 10.7× faster" },
        { label: "Round 4 · 120m Unbatched CAS Restore (6,868 blobs)", total: 35.0, restore: 0, cls: "c-clean", val: "35.0 s · 7,134 OIDC reqs" },
        { label: "Round 5 · 120m Batched Gzip CAS Restore (27 GETs)", total: 6.35, restore: 0, cls: "c-abr", val: "6.35 s · 5.5× faster (33× fewer reqs)" },
        { label: "Round 5 · 120m CAS 2nd Dedup Capture (6,868 digests)", total: 0.85, restore: 0, cls: "c-abr", val: "0.85 s · 7.8× faster (0 B uploaded)" },
        { label: "Round 5 · 120m Sharded Archive Restore (14,757 files)", total: 0.92, restore: 0, cls: "c-abr", val: "0.92 s · 2.75× faster vs 129 ZIPs" }
      ],
      tasks: [
        { label: "OIDC Request Reduction (33×)", ex: 3, fc: 0, utd: 97 },
        { label: "CAS 2nd Capture Dedup", ex: 0, fc: 0, utd: 100 },
        { label: "Now in Android Exact UTD", ex: 0.4, fc: 0, utd: 99.6 },
        { label: "200m JVM Exact UTD", ex: 0, fc: 0, utd: 100 }
      ],
      facts: [
        "<strong>Binary + Gzip CAS Batching (ABR-32):</strong> Collapsed 6,868 blob transfers into <strong>28 batch PUTs / 27 batch GETs</strong>, cutting OIDC requests from 7,134 → 216 (<strong>33× reduction</strong>).",
        "<strong>Same-FS Atomic Staging (ABR-37):</strong> Staging inside <code>.agent-build-reuse/.tmp/</code> eliminated cross-device <code>/tmp</code> copies with O(1) <code>os.Rename</code>.",
        "<strong>Bounded-RAM Streaming (ABR-36):</strong> Disk-spilling buffers keep peak RAM bounded on 512 MiB Cloud Run instances and 205 MB Android builds."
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
    const hasOutcomes = data.tasks.length > 0;
    document.getElementById("bench-outcome-title").textContent = hasOutcomes
      ? "Task Outcome Breakdown" : "Measurement Notes";
    document.getElementById("bench-outcome-description").hidden = !hasOutcomes;
    document.getElementById("bench-outcome-legend").hidden = !hasOutcomes;

    if (titleEl) titleEl.textContent = data.name;
    if (subEl) subEl.textContent = data.subtitle;
    if (runLink) {
      runLink.href = data.runUrl;
      runLink.textContent = `Live Run #${data.runId} ↗`;
    }

    if (barsEl) {
      barsEl.innerHTML = data.bars
        .map((b) => {
          const restorePct = b.restore > 0 ? Math.max(2.5, (b.restore / data.maxSeconds) * 100) : 0;
          const gradlePct = Math.max(3, ((b.total - b.restore) / data.maxSeconds) * 100);
          return `
            <div>
              <div class="chart-row-head">
                <span class="chart-label">${b.label}</span>
                <span class="chart-val">${b.val}</span>
              </div>
              <div class="chart-track">
                ${restorePct > 0 ? `<div class="chart-seg c-restore" data-target="${restorePct.toFixed(1)}" style="width:0%"></div>` : ""}
                <div class="chart-seg ${b.cls}" data-target="${gradlePct.toFixed(1)}" style="width:0%">${b.total}s</div>
              </div>
            </div>
          `;
        })
        .join("");

      requestAnimationFrame(() => {
        barsEl.querySelectorAll(".chart-seg").forEach((seg) => {
          seg.style.width = `${seg.dataset.target}%`;
        });
      });
    }

    if (tasksEl) {
      const fmtPct = (p) => (p > 99 && p < 100 ? p.toFixed(1) : `${Math.round(p)}`);
      tasksEl.innerHTML = data.tasks
        .map((t) => {
          const total = t.ex + t.fc + t.utd || 1;
          const utdPct = (t.utd / total) * 100;
          const fcPct = (t.fc / total) * 100;
          const exPct = (t.ex / total) * 100;
          const summary =
            key === "evolution"
              ? `${t.utd}% saved`
              : key === "xcode" || key === "rust" || key === "ninja"
                ? `${t.utd} skipped · ${t.ex} compiled`
                : `${t.utd} UTD · ${t.fc} FC · ${t.ex} EX`;
          const utdLabel = key === "xcode" || key === "rust" || key === "ninja" ? "skipped" : "UTD";
          const exLabel = key === "xcode" || key === "rust" || key === "ninja" ? "compiled" : "EX";
          return `
            <div>
              <div class="chart-row-head">
                <span class="chart-label">${t.label}</span>
                <span class="chart-val">${summary}</span>
              </div>
              <div class="chart-track">
                ${utdPct > 0 ? `<div class="chart-seg c-abr" data-target="${utdPct.toFixed(1)}" style="width:0%">${utdPct > 18 ? `${fmtPct(utdPct)}% ${utdLabel}` : ""}</div>` : ""}
                ${fcPct > 0 ? `<div class="chart-seg c-http" data-target="${fcPct.toFixed(1)}" style="width:0%">${fcPct > 18 ? `${fmtPct(fcPct)}% FC` : ""}</div>` : ""}
                ${exPct > 0 ? `<div class="chart-seg c-clean" data-target="${exPct.toFixed(1)}" style="width:0%">${exPct > 18 ? `${fmtPct(exPct)}% ${exLabel}` : ""}</div>` : ""}
              </div>
            </div>
          `;
        })
        .join("");

      requestAnimationFrame(() => {
        tasksEl.querySelectorAll(".chart-seg").forEach((seg) => {
          seg.style.width = `${seg.dataset.target}%`;
        });
      });
    }

    if (factsEl) {
      factsEl.innerHTML = data.facts.map((f) => `<li>${f}</li>`).join("");
    }

    const prEl = document.getElementById("bench-pr-callout");
    if (prEl) {
      if (data.prNote) {
        prEl.style.display = "flex";
        prEl.innerHTML = `
          <div>
            <div class="sw-label">${data.prNote.label}</div>
            <div class="sw-text">${data.prNote.desc}</div>
          </div>
          <div class="sw-metrics">
            ${data.prNote.stats.map((s) => `<div class="sw-stat"><strong>${s.val}</strong><span>${s.sub}</span></div>`).join("")}
          </div>
        `;
      } else {
        prEl.style.display = "none";
      }
    }
  }

  // ---------------------------------------------------------------------------
  // 4. Video Theater Chapter Switcher
  // ---------------------------------------------------------------------------
  const CHAPTERS = {
    race: {
      src: "videos/build-race-nowinandroid.webm",
      poster: "videos/build-race-nowinandroid.png",
      urlLabel: "shot-scraper · videos/build-race-nowinandroid.webm",
      desc: "Live android/nowinandroid (150.7 s → 25.8 s) and Apple Silicon SwiftPM (21.2 s → 2.5 s) timelines plus architecture flow."
    },
    benchmarks: {
      src: "videos/benchmark-explorer.webm",
      poster: "videos/benchmark-explorer.png",
      urlLabel: "shot-scraper · videos/benchmark-explorer.webm",
      desc: "Interactive comparison across android/nowinandroid, 200-module JVM, 120-module JVM, live macos-latest Xcode/SwiftPM, and CAS evolution."
    },
    quickstart: {
      src: "videos/quickstart-workflow.webm",
      poster: "videos/quickstart-workflow.png",
      urlLabel: "shot-scraper · videos/quickstart-workflow.webm",
      desc: "One-command init, serverless gs:///s3:// backends, Gradle OIDC restore, and verified macos-latest Xcode/SwiftPM logs."
    }
  };

  function selectChapter(key) {
    const ch = CHAPTERS[key] || CHAPTERS.race;
    document.querySelectorAll(".chapter-btn").forEach((btn) => {
      btn.classList.toggle("active", btn.dataset.chapter === key);
    });
    const video = document.getElementById("theater-video");
    const source = document.getElementById("theater-source");
    const urlEl = document.getElementById("theater-url");
    const descEl = document.getElementById("theater-desc");
    const dlEl = document.getElementById("theater-download");

    if (urlEl) urlEl.textContent = ch.urlLabel;
    if (descEl) descEl.textContent = ch.desc;
    if (dlEl) dlEl.href = ch.src;
    if (video && source) {
      video.poster = ch.poster;
      source.src = ch.src;
      video.load();
      video.play().catch(() => {});
    }
  }

  // ---------------------------------------------------------------------------
  // 5. Gradle Agent Setup Playbook (Slide 08) & All Build Systems (Slide 09)
  // ---------------------------------------------------------------------------
  const GRADLE_SETUP_STEPS = {
    keys: {
      filename: "01-install-keys-and-storage.sh",
      note: "<strong>Zero CI secrets:</strong> keep <code>ed25519-priv:</code> only on the coding agent. Store <code>ed25519-pub:</code> in GitHub repository variable <code>vars.ABR_SIGNING_PUBLIC_KEY</code>.",
      code: `# 1. Install the static CLI (macOS / Linux via Homebrew, or grab v0.6.0 Windows/Linux/macOS binary)
brew tap cdsap/agent-build-reuse https://github.com/cdsap/agent-build-reuse
brew install agent-build-reuse

# 2. Generate an asymmetric Ed25519 signing keypair (once per repo)
agent-build-reuse keygen
# -> Export on coding agent: AGENT_BUILD_REUSE_SIGNING_PRIVATE_KEY="ed25519-priv:..."
# -> Put in GitHub repo vars: ABR_SIGNING_PUBLIC_KEY="ed25519-pub:..."

# 3. Pick a storage backend (Option A: serverless bucket — zero server to manage)
export ABR_SERVER_URL="gs://your-abr-bucket/cache"   # or s3://your-abr-bucket/cache

# Option B: Scale-to-zero Cloud Run v2 + GCS V4 Signed URLs + Keyless GitHub OIDC
./scripts/deploy-gcp.sh --project your-gcp-project --repo org/your-gradle-app --env prod --oidc

# 4. Verify local Gradle wrapper, Git HEAD, signing mode, and remote store connectivity
agent-build-reuse doctor --remote "$ABR_SERVER_URL"`
    },
    agent: {
      filename: "02-wire-coding-agent.sh + mcp.json",
      note: "<strong>Pro tip:</strong> check out the repo at the <strong>same path</strong> on both agent and CI (e.g. <code>/tmp/abr-workspace/app</code>) so Gradle <code>.gradle</code> execution history unlocks <code>99.6% UP-TO-DATE</code>.",
      code: `# 1. Auto-detect Gradle/Android wrapper & scaffold AGENTS.md, CI workflow, and Git hooks
cd /tmp/abr-workspace/app
agent-build-reuse init \\
  --remote "$ABR_SERVER_URL" \\
  --write-ci \\
  --write-agent-guide \\
  --install-hooks

# 2. Register the stdio MCP server in Claude Code / Codex / Cursor / Antigravity:
# {
#   "mcpServers": {
#     "agent-build-reuse": {
#       "command": "agent-build-reuse",
#       "args": ["mcp"]
#     }
#   }
# }
# Exposes: abr_doctor, abr_session_status, abr_run, abr_capture, abr_restore_preview, abr_keygen

# 3. Agent environment variables (set in remote devbox / sandbox):
export ABR_SERVER_URL="gs://your-abr-bucket/cache"          # or Cloud Run URL
export AGENT_BUILD_REUSE_SIGNING_PRIVATE_KEY="ed25519-priv:..."
# If using Cloud Run instead of direct gs:// ADC / s3:// IAM:
# export AGENT_BUILD_REUSE_PRODUCER_TOKEN="<PRODUCER_WRITE token>"`
    },
    capture: {
      filename: "03-agent-build-and-publish.sh",
      note: "<strong>How it works:</strong> <code>--quiesce</code> flushes Gradle's daemon before packing; <code>--auto-discover-gradle</code> finds all modules + <code>build-logic</code> + history; <code>--bundle-shards 16</code> balances parallel transfer.",
      code: `# Run inside the coding agent workspace (/tmp/abr-workspace/app)
agent-build-reuse session start

# 1. Agent builds & tests normally (stacked on your existing Gradle build cache)
agent-build-reuse run -- ./gradlew :app:assembleDebug --build-cache
git add -A && git commit -m "Implement feature"

# 2. Quiesce daemon, capture all module build dirs + Gradle history, sign & bind HEAD
agent-build-reuse project-state capture \\
  --repo org/your-gradle-app \\
  --profile incremental-experimental \\
  --quiesce \\
  --auto-discover-gradle \\
  --bundle-shards 16 \\
  --remote "$ABR_SERVER_URL" \\
  --publish-checkpoint \\
  --bind-commit HEAD

# 3. (Optional) Capture signed JUnit test evidence so CI skips unchanged passing tests:
# agent-build-reuse test-evidence capture --task :app:testDebugUnitTest \\
#   --junit-dir app/build/test-results/testDebugUnitTest --out .agent-build-reuse/test-evidence.json
git push origin HEAD`
    },
    ci: {
      filename: ".github/workflows/ci.yml",
      note: "<strong>Fail-open guarantee:</strong> if no checkpoint exists, signature fails, or JDK/Gradle differs, <code>restore-checkpoint@v0</code> logs a <code>$GITHUB_STEP_SUMMARY</code> card and Gradle runs normally.",
      code: `jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v7
        with:
          path: /tmp/abr-workspace/app    # Matches agent path for incremental history
      - uses: actions/setup-java@v6
        with: { distribution: temurin, java-version: "21" }
      - uses: gradle/actions/setup-gradle@v6

      - name: Restore verified coding-agent checkpoint (zero-secret Ed25519)
        uses: cdsap/agent-build-reuse/.github/actions/restore-checkpoint@v0
        with:
          server-url: \${{ vars.ABR_SERVER_URL }}             # gs://..., s3://..., or Cloud Run URL
          signing-public-key: \${{ vars.ABR_SIGNING_PUBLIC_KEY }}
          working-directory: /tmp/abr-workspace/app
          cli-version: v0.6.0
          build-system: gradle
          profile: incremental-experimental
          allow-experimental-history: "true"
          fallback-ancestors: "5"                             # Walks HEAD^2 on PR merge commits

      - name: Build (stacked on setup-gradle -> up to 99.6% UP-TO-DATE)
        working-directory: /tmp/abr-workspace/app
        run: ./gradlew :app:assembleDebug --no-daemon`
    }
  };

  function selectGradleStep(key) {
    const step = GRADLE_SETUP_STEPS[key] || GRADLE_SETUP_STEPS.keys;
    document.querySelectorAll(".setup-step").forEach((btn) => {
      btn.classList.toggle("active", btn.dataset.gstep === key);
    });
    const fn = document.getElementById("gstep-filename");
    const code = document.getElementById("gstep-code");
    const note = document.getElementById("gstep-note");
    if (fn) fn.textContent = step.filename;
    if (code) code.textContent = step.code;
    if (note) note.innerHTML = step.note;
  }

  const QUICKSTART_TABS = {
    ci: {
      filename: "gradle-agent-and-ci.yml",
      code: `# ── CODING AGENT (Producer) ──────────────────────────────────────────────
./gradlew :app:assembleDemoDebug --build-cache
git commit -am "Implement change"
agent-build-reuse project-state capture \\
  --repo org/app --profile incremental-experimental --quiesce \\
  --auto-discover-gradle --bundle-shards 16 \\
  --remote "$ABR_SERVER_URL" --publish-checkpoint --bind-commit HEAD

# ── GITHUB ACTIONS CI (Consumer · zero-secret Ed25519) ───────────────────
- uses: actions/checkout@v7
  with: { path: /tmp/abr-workspace/app }
- uses: gradle/actions/setup-gradle@v6
- uses: cdsap/agent-build-reuse/.github/actions/restore-checkpoint@v0
  with:
    server-url: \${{ vars.ABR_SERVER_URL }}
    signing-public-key: \${{ vars.ABR_SIGNING_PUBLIC_KEY }}
    working-directory: /tmp/abr-workspace/app
    cli-version: v0.6.0
    build-system: gradle
    profile: incremental-experimental
    allow-experimental-history: "true"
    fallback-ancestors: "5"
- run: ./gradlew :app:assembleDemoDebug --no-daemon
  working-directory: /tmp/abr-workspace/app`
    },
    xcode: {
      filename: "xcode-ios-macos.yml",
      code: `# ── CODING AGENT (macOS · stacked with Xcode 26 Compilation Cache) ───────
agent-build-reuse xcode normalize-mtimes
xcodebuild -scheme App -destination 'generic/platform=iOS Simulator' \\
  -derivedDataPath .abr-derived-data COMPILATION_CACHE_ENABLE_CACHING=YES build
agent-build-reuse project-state capture \\
  --repo org/ios-app --build-system xcode --profile outputs-only \\
  --auto-discover-xcode --derived-data-path .abr-derived-data \\
  --include-compilation-cache --bundle-shards 16 \\
  --remote gs://your-abr-bucket/cache --publish-checkpoint --bind-commit HEAD

# ── GITHUB ACTIONS CI (macos-latest) ─────────────────────────────────────
- uses: cdsap/agent-build-reuse/.github/actions/restore-checkpoint@v0
  with:
    server-url: gs://your-abr-bucket/cache
    signing-public-key: \${{ vars.ABR_SIGNING_PUBLIC_KEY }}
    cli-version: v0.6.0
    build-system: xcode
    normalize-git-mtimes: "true"
    fallback-ancestors: "5"
- run: xcodebuild -scheme App -destination 'generic/platform=iOS Simulator' \\
    -derivedDataPath .abr-derived-data COMPILATION_CACHE_ENABLE_CACHING=YES build`
    },
    swiftpm: {
      filename: "swiftpm-agent-and-ci.yml",
      code: `# ── CODING AGENT (SwiftPM · macOS or Linux) ──────────────────────────────
agent-build-reuse xcode normalize-mtimes
swift build
agent-build-reuse project-state capture \\
  --repo org/swift-pkg --build-system swiftpm --profile outputs-only \\
  --auto-discover-swiftpm --bundle-shards 16 \\
  --remote gs://your-abr-bucket/cache --publish-checkpoint --bind-commit HEAD

# ── GITHUB ACTIONS CI (macos-latest / ubuntu-latest) ─────────────────────
- uses: cdsap/agent-build-reuse/.github/actions/restore-checkpoint@v0
  with:
    server-url: gs://your-abr-bucket/cache
    signing-public-key: \${{ vars.ABR_SIGNING_PUBLIC_KEY }}
    cli-version: v0.6.0
    build-system: swiftpm
    normalize-git-mtimes: "true"
    fallback-ancestors: "5"
- run: swift build
# Optional signed test skipping (from verified test-evidence.json):
# SKIP=$(agent-build-reuse test-evidence export-apple-skip-args --format swift-test --in test-evidence.json)
# swift test $SKIP`
    },
    rust: {
      filename: "rust-cargo-agent-and-ci.yml",
      code: `# ── CODING AGENT (Rust Cargo · skips linking & proc-macro rebuilds) ──────
agent-build-reuse rust normalize-mtimes
cargo build
agent-build-reuse project-state capture \\
  --repo org/rust-cli --build-system rust --profile outputs-only \\
  --auto-discover-rust --target-dir target --bundle-shards 16 \\
  --compression auto \\
  --remote s3://your-abr-bucket/cache --publish-checkpoint --bind-commit HEAD

# ── GITHUB ACTIONS CI (ubuntu / macos / windows-latest) ──────────────────
- uses: cdsap/agent-build-reuse/.github/actions/restore-checkpoint@v0
  with:
    server-url: s3://your-abr-bucket/cache
    signing-public-key: \${{ vars.ABR_SIGNING_PUBLIC_KEY }}
    cli-version: v0.6.0
    build-system: rust
    normalize-git-mtimes: "true"
    fallback-ancestors: "5"
- run: cargo build`
    },
    ninja: {
      filename: "cmake-ninja-agent-and-ci.yml",
      code: `# ── CODING AGENT (CMake + Ninja · defeats .ninja_log mtime trap) ─────────
agent-build-reuse ninja normalize-mtimes
cmake -B build -G Ninja -DCMAKE_BUILD_TYPE=Release
ninja -C build
agent-build-reuse project-state capture \\
  --repo org/cpp-lib --build-system ninja --profile outputs-only \\
  --auto-discover-ninja --build-dir build --bundle-shards 16 \\
  --remote gs://your-abr-bucket/cache --publish-checkpoint --bind-commit HEAD

# ── GITHUB ACTIONS CI (Linux / macOS / Windows) ──────────────────────────
- uses: cdsap/agent-build-reuse/.github/actions/restore-checkpoint@v0
  with:
    server-url: gs://your-abr-bucket/cache
    signing-public-key: \${{ vars.ABR_SIGNING_PUBLIC_KEY }}
    cli-version: v0.6.0
    build-system: ninja
    normalize-git-mtimes: "true"
    fallback-ancestors: "5"
- run: ninja -C build`
    },
    go: {
      filename: "go-gocache-and-test-evidence.sh",
      code: `# ── CODING AGENT (Go GOCACHE + signed go test -json evidence) ────────────
agent-build-reuse go normalize-mtimes
GOCACHE="$PWD/.gocache" go test -json ./... > /tmp/go-test.json
agent-build-reuse project-state capture \\
  --repo org/go-svc --build-system go --profile outputs-only \\
  --auto-discover-go --go-cache-dir .gocache --bundle-shards 16 \\
  --remote gs://your-abr-bucket/cache --publish-checkpoint --bind-commit HEAD
agent-build-reuse test-evidence capture \\
  --repo org/go-svc --go-test-json /tmp/go-test.json --out .agent-build-reuse/test-evidence.json

# ── GITHUB ACTIONS CI ────────────────────────────────────────────────────
agent-build-reuse restore \\
  --repo org/go-svc --build-system go --commit HEAD --fallback-ancestors 5 \\
  --remote gs://your-abr-bucket/cache --signing-public-key "$ABR_SIGNING_PUBLIC_KEY"
SKIP=$(agent-build-reuse test-evidence export-go-skip-args \\
  --in .agent-build-reuse/test-evidence.json --signing-public-key "$ABR_SIGNING_PUBLIC_KEY")
GOCACHE="$PWD/.gocache" go test $SKIP ./...`
    },
    node: {
      filename: "node-typescript-agent-and-ci.sh",
      code: `# ── CODING AGENT (TypeScript / Next.js / Turborepo) ──────────────────────
agent-build-reuse node normalize-mtimes
npx tsc --incremental            # or npm run build (dist/, .next/, .turbo/, *.tsbuildinfo)
agent-build-reuse project-state capture \\
  --repo org/web-app --build-system node --profile outputs-only \\
  --auto-discover-node --bundle-shards 16 \\
  --remote s3://your-abr-bucket/cache --publish-checkpoint --bind-commit HEAD

# ── GITHUB ACTIONS CI ────────────────────────────────────────────────────
agent-build-reuse restore \\
  --repo org/web-app --build-system node --commit HEAD --fallback-ancestors 5 \\
  --remote s3://your-abr-bucket/cache --signing-public-key "$ABR_SIGNING_PUBLIC_KEY"
npx tsc --incremental`
    },
    init: {
      filename: "init-doctor-gc-terraform.sh",
      code: `# Install CLI (Homebrew macOS/Linux, or v0.6.0 Windows/Linux/macOS static binary)
brew tap cdsap/agent-build-reuse https://github.com/cdsap/agent-build-reuse
brew install agent-build-reuse

# One-command onboarding: detects build system, writes CI workflow + AGENTS.md + hooks
agent-build-reuse init --remote gs://your-abr-bucket/cache \\
  --write-ci --write-agent-guide --install-hooks

# Diagnose toolchain, Git HEAD/tree, signing mode, and store connectivity
agent-build-reuse doctor --remote gs://your-abr-bucket/cache

# Serverless garbage collection across local, gs://, or s3:// stores
agent-build-reuse gc --remote gs://your-abr-bucket/cache --older-than 7d --dry-run

# Infrastructure modules (zero manual cloud setup)
./scripts/deploy-gcp.sh --project my-proj --repo org/app --env prod --oidc
terraform -chdir=infra/terraform/aws init && terraform -chdir=infra/terraform/aws apply`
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
      { cls: "note", text: "Shard 000 (71.4 MiB :app/build) -> POST /upload-url -> Direct GCS V4 Signed PUT" },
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
      { cls: "ok", text: "551 actionable tasks: 2 executed, 549 up-to-date  (99.6% UP-TO-DATE)" },
      { cls: "ok", text: "Total CI time: 25.8 s  (-82.9% vs 150.7 s clean, -25.0% vs 34.4 s warm HTTP cache)" }
    ],
    prmerge: [
      { cls: "cmd", text: "$ git log --oneline -n 2" },
      { cls: "dim", text: "a91f402 Synthetic GitHub PR merge commit (HEAD^2 edits SettingsViewModel.kt)" },
      { cls: "cmd", text: "$ agent-build-reuse restore --commit HEAD --fallback-ancestors 5 ..." },
      { cls: "note", text: "Exact commit miss -> walking PR merge parent HEAD^2 -> matched 2982e63cb691" },
      { cls: "ok", text: "CI restore: restored=true matchMode=ANCESTOR_FALLBACK artifacts=23 durationMs=3734" },
      { cls: "cmd", text: "$ ./gradlew :app:assembleDemoDebug --no-build-cache --no-daemon" },
      { cls: "dim", text: "> Task :feature:settings:impl:compileDemoDebugKotlin (incremental)" },
      { cls: "ok", text: "BUILD SUCCESSFUL in 46s" },
      { cls: "ok", text: "551 actionable tasks: 19 executed, 532 up-to-date  (96.6% UP-TO-DATE, -66.4% vs clean)" }
    ],
    xcode: [
      { cls: "cmd", text: "$ # Live macos-26-arm64 Real-World Benchmarks (Run #49696391201 · Xcode 26.6 / Swift 6.3.3)" },
      { cls: "dim", text: "swiftlang/swift-syntax (603.0.0) · Clean CI: 151.8 s (237 compiles) | Naive Cache: 108.3 s (240 compiles, 0% saved)" },
      { cls: "ok", text: "swift-syntax ABR Exact: 35.0 s (-76.9% / 4.3×) · 3 / 237 compiles (98.7% skipped)" },
      { cls: "ok", text: "swift-syntax ABR +1 Edit: 17.5 s (-88.5% / 8.7×) · 7 / 237 compiles (97.0% skipped)" },
      { cls: "dim", text: "100-Module Swift (1,200 files) · Clean: 39.9 s (569) | Naive Cache: 34.4 s (553)" },
      { cls: "ok", text: "100-Module Swift ABR Exact: 14.5 s (2.8×, 0 / 569 compiles) | +1 Edit: 11.4 s (3.5×, 2 / 569)" },
      { cls: "ok", text: "airbnb/lottie-ios (iOS Simulator): 3 / 604 compiles (99.5% skipped) vs 604/604 Naive Cache" },
      { cls: "ok", text: "nicklockwood/SwiftFormat.xcodeproj: 2 / 206 compiles (SwiftCompile 105.5s -> 0.0s; 4.2s +1 edit)" }
    ]
  };

  let termTimers = [];

  function playTerminal(sceneKey) {
    termTimers.forEach((t) => clearTimeout(t));
    termTimers = [];
    const lines = TERMINAL_SCENES[sceneKey] || TERMINAL_SCENES.restore;
    document.querySelectorAll(".log-tab").forEach((btn) => {
      btn.classList.toggle("active", btn.dataset.term === sceneKey);
    });
    const body = document.getElementById("term-body");
    if (!body) return;
    body.innerHTML = "";
    lines.forEach((line, idx) => {
      const tid = setTimeout(() => {
        const div = document.createElement("div");
        div.className = `log-line ${line.cls}`;
        div.textContent = line.text;
        body.appendChild(div);
        body.scrollTop = body.scrollHeight;
      }, idx * 210);
      termTimers.push(tid);
    });
  }

  // ---------------------------------------------------------------------------
  // 6. Keynote Presentation Mode Controller
  // ---------------------------------------------------------------------------
  let slides = [];
  let currentSlide = 0;
  let timelineAutoPlayed = false;

  function pad2(n) {
    return String(n).padStart(2, "0");
  }

  function updateSlideChrome(idx) {
    if (!slides.length) return;
    currentSlide = Math.max(0, Math.min(slides.length - 1, idx));
    const total = slides.length;
    const label = `${pad2(currentSlide + 1)} / ${pad2(total)}`;
    const title = slides[currentSlide].dataset.title || `Slide ${currentSlide + 1}`;
    const pct = ((currentSlide + 1) / total) * 100;

    const progress = document.getElementById("progress-fill");
    const counter = document.getElementById("chrome-counter");
    const dockIdx = document.getElementById("dock-index");
    const dockTitle = document.getElementById("dock-title");
    if (progress) progress.style.width = `${pct.toFixed(2)}%`;
    if (counter) counter.textContent = label;
    if (dockIdx) dockIdx.textContent = label;
    if (dockTitle) dockTitle.textContent = title;

    document.querySelectorAll(".overview-card").forEach((card, i) => {
      card.classList.toggle("active", i === currentSlide);
    });

    if (slides[currentSlide].id === "timeline" && !timelineAutoPlayed) {
      timelineAutoPlayed = true;
      startRace(currentRaceKey);
    }
  }

  function goToSlide(idx, instant = false) {
    if (!slides.length) return;
    const targetIdx = Math.max(0, Math.min(slides.length - 1, idx));
    updateSlideChrome(targetIdx);
    slides[targetIdx].scrollIntoView({ behavior: instant ? "instant" : "smooth", block: "start" });
  }

  function setTheme(theme) {
    const next = theme === "dark" ? "dark" : "light";
    document.documentElement.dataset.theme = next;
    try {
      localStorage.setItem("abr-presentation-theme", next);
    } catch (_) {}
  }

  function toggleTheme() {
    const cur = document.documentElement.dataset.theme || "light";
    setTheme(cur === "dark" ? "light" : "dark");
  }

  function toggleOverview(force) {
    const modal = document.getElementById("overview-modal");
    if (!modal) return;
    const show = typeof force === "boolean" ? force : modal.hidden;
    modal.hidden = !show;
  }

  function toggleFullscreen() {
    if (!document.fullscreenElement) {
      document.documentElement.requestFullscreen?.().catch(() => {});
    } else {
      document.exitFullscreen?.().catch(() => {});
    }
  }

  function buildOverviewGrid() {
    const grid = document.getElementById("overview-grid");
    if (!grid) return;
    grid.innerHTML = slides
      .map((slide, i) => {
        const heading = slide.querySelector("h1, h2")?.textContent?.trim() || slide.dataset.title || "";
        const title = slide.dataset.title || `Slide ${i + 1}`;
        return `
          <button class="overview-card ${i === currentSlide ? "active" : ""}" type="button" data-overview-jump="${i}">
            <div class="overview-num">${pad2(i + 1)} / ${pad2(slides.length)} · ${title}</div>
            <h4>${heading}</h4>
          </button>
        `;
      })
      .join("");
    grid.querySelectorAll("[data-overview-jump]").forEach((btn) => {
      btn.addEventListener("click", () => {
        toggleOverview(false);
        goToSlide(Number(btn.dataset.overviewJump));
      });
    });
  }

  function initPresentationMode() {
    slides = Array.from(document.querySelectorAll(".slide"));
    try {
      const saved = localStorage.getItem("abr-presentation-theme");
      if (saved === "dark" || saved === "light") setTheme(saved);
    } catch (_) {}

    buildOverviewGrid();
    updateSlideChrome(0);

    if ("IntersectionObserver" in window) {
      const observer = new IntersectionObserver(
        (entries) => {
          let best = null;
          entries.forEach((entry) => {
            if (entry.isIntersecting && (!best || entry.intersectionRatio > best.intersectionRatio)) {
              best = entry;
            }
          });
          if (best) {
            const idx = slides.indexOf(best.target);
            if (idx >= 0) updateSlideChrome(idx);
          }
        },
        { threshold: [0.35, 0.6] }
      );
      slides.forEach((s) => observer.observe(s));
    }

    document.querySelectorAll("[data-slide-jump]").forEach((el) => {
      el.addEventListener("click", (e) => {
        e.preventDefault();
        goToSlide(Number(el.dataset.slideJump));
      });
    });

    document.getElementById("prev-slide")?.addEventListener("click", () => goToSlide(currentSlide - 1));
    document.getElementById("next-slide")?.addEventListener("click", () => goToSlide(currentSlide + 1));
    document.getElementById("open-overview")?.addEventListener("click", () => toggleOverview());
    document.getElementById("toggle-grid")?.addEventListener("click", () => toggleOverview());
    document.getElementById("close-overview")?.addEventListener("click", () => toggleOverview(false));
    document.getElementById("toggle-theme")?.addEventListener("click", () => toggleTheme());
    document.getElementById("toggle-fullscreen")?.addEventListener("click", () => toggleFullscreen());

    document.addEventListener("keydown", (e) => {
      const tag = (e.target && e.target.tagName) || "";
      if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT") return;
      if (e.metaKey || e.ctrlKey || e.altKey) return;

      const modal = document.getElementById("overview-modal");
      const modalOpen = modal && !modal.hidden;

      if (e.key === "Escape" && modalOpen) {
        e.preventDefault();
        toggleOverview(false);
        return;
      }
      if (e.key === "g" || e.key === "G") {
        e.preventDefault();
        toggleOverview();
        return;
      }
      if (e.key === "t" || e.key === "T") {
        e.preventDefault();
        toggleTheme();
        return;
      }
      if (e.key === "f" || e.key === "F") {
        e.preventDefault();
        toggleFullscreen();
        return;
      }
      if (/^[0-9]$/.test(e.key)) {
        const idx = e.key === "0" ? 9 : Number(e.key) - 1;
        if (idx < slides.length) {
          e.preventDefault();
          toggleOverview(false);
          goToSlide(idx);
        }
        return;
      }
      if (modalOpen) return;

      if (e.key === "ArrowRight" || e.key === "ArrowDown" || e.key === "PageDown") {
        e.preventDefault();
        goToSlide(currentSlide + 1);
      } else if (e.key === " " && tag !== "BUTTON" && tag !== "A") {
        e.preventDefault();
        goToSlide(currentSlide + 1);
      } else if (e.key === "ArrowLeft" || e.key === "ArrowUp" || e.key === "PageUp") {
        e.preventDefault();
        goToSlide(currentSlide - 1);
      } else if (e.key === "Home") {
        e.preventDefault();
        goToSlide(0);
      } else if (e.key === "End") {
        e.preventDefault();
        goToSlide(slides.length - 1);
      }
    });
  }

  // ---------------------------------------------------------------------------
  // 7. Wire up interactions
  // ---------------------------------------------------------------------------
  document.addEventListener("DOMContentLoaded", () => {
    initPresentationMode();
    document.querySelectorAll(".stage-col").forEach((btn) => {
      btn.addEventListener("click", () => setPipelineStage(btn.dataset.stage));
    });
    document.querySelectorAll(".race-tab").forEach((btn) => {
      btn.addEventListener("click", () => startRace(btn.dataset.race));
    });
    const replayBtn = document.getElementById("race-replay-btn");
    if (replayBtn) {
      replayBtn.addEventListener("click", () => startRace(currentRaceKey));
    }
    document.querySelectorAll(".bench-tab").forEach((btn) => {
      btn.addEventListener("click", () => renderBenchmark(btn.dataset.bench));
    });
    document.querySelectorAll(".chapter-btn").forEach((btn) => {
      btn.addEventListener("click", () => selectChapter(btn.dataset.chapter));
    });
    document.querySelectorAll(".setup-step").forEach((btn) => {
      btn.addEventListener("click", () => selectGradleStep(btn.dataset.gstep));
    });
    const gstepCopyBtn = document.getElementById("gstep-copy-btn");
    if (gstepCopyBtn) {
      gstepCopyBtn.addEventListener("click", () => {
        const text = document.getElementById("gstep-code")?.textContent || "";
        if (navigator.clipboard) {
          navigator.clipboard.writeText(text).then(() => {
            gstepCopyBtn.textContent = "Copied";
            setTimeout(() => (gstepCopyBtn.textContent = "Copy"), 1400);
          });
        }
      });
    }
    document.querySelectorAll(".qs-tab").forEach((btn) => {
      btn.addEventListener("click", () => selectQuickstartTab(btn.dataset.qs));
    });
    document.querySelectorAll(".log-tab").forEach((btn) => {
      btn.addEventListener("click", () => playTerminal(btn.dataset.term));
    });
    const copyBtn = document.getElementById("qs-copy-btn");
    if (copyBtn) {
      copyBtn.addEventListener("click", () => {
        const text = document.getElementById("qs-code")?.textContent || "";
        if (navigator.clipboard) {
          navigator.clipboard.writeText(text).then(() => {
            copyBtn.textContent = "Copied";
            setTimeout(() => (copyBtn.textContent = "Copy"), 1400);
          });
        }
      });
    }

    setPipelineStage("agent");
    startRace("nowinandroid");
    renderBenchmark("nowinandroid");
    selectGradleStep("keys");
    selectQuickstartTab("ci");
    playTerminal("restore");

    window.abrDemo = {
      goToSlide,
      toggleTheme,
      toggleOverview,
      setPipelineStage,
      startRace,
      renderBenchmark,
      selectChapter,
      selectGradleStep,
      selectQuickstartTab,
      playTerminal
    };
  });
})();
