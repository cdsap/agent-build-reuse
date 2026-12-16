// Run: shot-scraper javascript site/index.html -i scripts/test-site-benchmarks.js
(() => {
  const cases = [
    ["rust", "49785351869", ["36.53 s", "3.04 s", "2.88 s", "0.97 s", "sccache"]],
    ["ninja", "49785359402", ["81.56 s", "1.16 s", "0.22 s", "ccache"]],
    ["evidence", "49789521165", ["49.42 s", "13.53 s", "216 ms"]],
    ["compression", "49785351869", ["0.65 s", "0.25 s", "747.2 MB"]],
  ];
  for (const [key, run, values] of cases) {
    const button = document.querySelector(`.bench-tab[data-bench="${key}"]`);
    if (!button) throw new Error(`Missing benchmark tab: ${key}`);
    button.click();
    if (!button.classList.contains("active")) throw new Error(`Inactive tab: ${key}`);
    const link = document.querySelector("#bench-run-link");
    if (link.href !== `https://github.com/cdsap/agent-build-reuse/actions/runs/${run}`) {
      throw new Error(`Wrong provenance for ${key}: ${link.href}`);
    }
    const text = document.querySelector("#benchmarks").textContent;
    for (const value of values) {
      if (!text.includes(value)) throw new Error(`Missing ${key} result: ${value}`);
    }
    const notesOnly = key === "evidence" || key === "compression";
    if (document.querySelector("#bench-outcome-description").hidden !== notesOnly) {
      throw new Error(`Wrong outcome description visibility for ${key}`);
    }
    const legendHidden = getComputedStyle(document.querySelector("#bench-outcome-legend")).display === "none";
    if (legendHidden !== notesOnly) throw new Error(`Wrong outcome legend visibility for ${key}`);
    for (const segment of document.querySelectorAll("#bench-bars [data-target]")) {
      const width = Number(segment.dataset.target);
      if (!Number.isFinite(width) || width < 0 || width > 100) {
        throw new Error(`Invalid chart width for ${key}: ${width}`);
      }
    }
  }
  document.querySelector('.bench-tab[data-bench="rust"]').click();
  if (document.querySelector("#bench-outcome-description").hidden) {
    throw new Error("Task outcomes did not return after leaving compression");
  }
  return { passed: cases.map(([key]) => key) };
})();
