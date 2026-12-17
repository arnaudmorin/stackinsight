// Renders the charts of the current page from the #chart-data JSON, and
// again after each htmx swap.
(function () {
  "use strict";

  const charts = [];
  let unit = "";

  function css(name) {
    return getComputedStyle(document.documentElement).getPropertyValue(name).trim();
  }

  // Formats a value; durations are in seconds (see duration in server.go).
  function fmt(v) {
    v = Number(v);
    if (unit !== "duration") return v.toLocaleString();
    const h = v / 3600;
    if (v < 3600) return Math.floor(v / 60) + " min";
    if (h < 48) return h.toFixed(1) + " h";
    return (h / 24).toFixed(1) + " d";
  }

  function axisStyle() {
    return {
      axisLine: { lineStyle: { color: css("--border") } },
      axisTick: { show: false },
      axisLabel: { color: css("--text-secondary") },
      splitLine: { lineStyle: { color: css("--grid") } },
    };
  }

  function tooltip(trigger) {
    return {
      trigger: trigger,
      backgroundColor: css("--surface-1"),
      borderColor: css("--border"),
      textStyle: { color: css("--text-primary") },
      axisPointer: { type: trigger === "axis" ? "shadow" : "none", shadowStyle: { color: "rgba(127,127,127,0.08)" } },
      valueFormatter: fmt,
    };
  }

  function timeline(el, data) {
    const c = echarts.init(el, null, { renderer: "svg" });
    c.setOption({
      animation: false,
      grid: { left: 8, right: 16, top: 16, bottom: 8, containLabel: true },
      tooltip: tooltip("axis"),
      xAxis: Object.assign({ type: "category", data: data.timeline.map((p) => p.bucket) }, axisStyle(), { splitLine: { show: false } }),
      yAxis: Object.assign({ type: "value", axisLabel: { color: css("--text-secondary"), formatter: fmt } }, { splitLine: axisStyle().splitLine, axisLine: { show: false } }),
      series: [{
        name: data.metric,
        type: "bar",
        data: data.timeline.map((p) => p.value),
        barMaxWidth: 18,
        itemStyle: { color: css("--accent"), borderRadius: [4, 4, 0, 0] },
        emphasis: { itemStyle: { opacity: 0.85 } },
      }],
    });
    return c;
  }

  function companies(el, data) {
    const rows = data.companies.slice().reverse(); // largest on top
    const c = echarts.init(el, null, { renderer: "svg" });
    c.setOption({
      animation: false,
      grid: { left: 8, right: 56, top: 8, bottom: 8, containLabel: true },
      tooltip: tooltip("item"),
      xAxis: { type: "value", show: false },
      yAxis: Object.assign({ type: "category", data: rows.map((r) => r.name) }, axisStyle(), {
        axisLabel: { color: css("--text-secondary"), width: 150, overflow: "truncate" },
      }),
      series: [{
        name: data.metric,
        type: "bar",
        data: rows.map((r) => ({ value: r.value, key: r.key })),
        barMaxWidth: 16,
        itemStyle: { color: css("--accent"), borderRadius: [0, 4, 4, 0] },
        label: { show: true, position: "right", color: css("--text-secondary"), formatter: (p) => fmt(p.value) },
        cursor: "pointer",
      }],
    });
    c.on("click", (p) => {
      if (!p.data || !p.data.key) return; // "Others"
      const url = new URL(window.location.href);
      url.searchParams.set("company", p.data.key);
      window.location.href = url.toString();
    });
    return c;
  }

  function render() {
    while (charts.length) charts.pop().dispose();
    const node = document.getElementById("chart-data");
    if (!node || typeof echarts === "undefined") return;
    let data;
    try {
      data = JSON.parse(node.textContent);
    } catch (e) {
      return;
    }
    unit = data.unit || "";
    const t = document.getElementById("chart-timeline");
    if (t && data.timeline) charts.push(timeline(t, data));
    const co = document.getElementById("chart-companies");
    if (co && data.companies) charts.push(companies(co, data));
  }

  // Releases multi-select: keep the summary text and the "every release"
  // marker in sync with the checked boxes.
  function syncReleases() {
    const menu = document.getElementById("releases");
    if (!menu) return;
    const checked = Array.from(menu.querySelectorAll('input[type="checkbox"]:checked')).map((i) => i.value);
    menu.querySelector('input[type="hidden"]').disabled = checked.length > 0;
    document.getElementById("releases-summary").textContent =
      checked.length === 0 ? "All releases" : checked.length <= 2 ? checked.join(", ") : checked.length + " releases";
  }
  document.addEventListener("change", (e) => {
    if (e.target.closest && e.target.closest("#releases")) syncReleases();
  });
  document.addEventListener("click", (e) => {
    const btn = e.target.closest && e.target.closest('[data-action="all-releases"]');
    if (btn) {
      const menu = document.getElementById("releases");
      menu.querySelectorAll('input[type="checkbox"]').forEach((i) => (i.checked = false));
      syncReleases();
      menu.open = false;
      menu.dispatchEvent(new Event("change", { bubbles: true }));
      return;
    }
    // Close the dropdowns on a click elsewhere.
    const rel = document.getElementById("releases");
    if (rel && rel.open && !rel.contains(e.target)) rel.open = false;
    const results = document.getElementById("person-results");
    if (results && !e.target.closest(".person-search")) results.innerHTML = "";
  });
  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape") {
      const rel = document.getElementById("releases");
      if (rel) rel.open = false;
      const results = document.getElementById("person-results");
      if (results) results.innerHTML = "";
      return;
    }
    // Arrow keys move between the person box and its suggestions.
    if (e.key !== "ArrowDown" && e.key !== "ArrowUp") return;
    const box = e.target.closest && e.target.closest(".person-search");
    if (!box) return;
    const links = Array.from(box.querySelectorAll(".people a"));
    if (!links.length) return;
    e.preventDefault();
    const i = links.indexOf(document.activeElement);
    const next = e.key === "ArrowDown" ? Math.min(i + 1, links.length - 1) : i - 1;
    (next < 0 ? box.querySelector("input") : links[next]).focus();
  });

  document.addEventListener("input", (e) => {
    if (e.target.id !== "person-q" || e.target.value !== "") return;
    const person = document.querySelector('#filters input[name="person"]');
    if (!person) return;
    person.remove();
    document.getElementById("filters").dispatchEvent(new Event("change", { bubbles: true }));
  });

  window.addEventListener("resize", () => charts.forEach((c) => c.resize()));
  window.matchMedia("(prefers-color-scheme: dark)").addEventListener("change", render);
  document.addEventListener("DOMContentLoaded", render);
  document.addEventListener("htmx:afterSettle", render);
  document.addEventListener("htmx:historyRestore", render);
})();
