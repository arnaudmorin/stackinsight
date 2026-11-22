// Renders the charts of the current page from the #chart-data JSON, and
// again after each htmx swap.
(function () {
  "use strict";

  const charts = [];

  function css(name) {
    return getComputedStyle(document.documentElement).getPropertyValue(name).trim();
  }

  function fmt(v) {
    return Number(v).toLocaleString();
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
    const t = document.getElementById("chart-timeline");
    if (t && data.timeline) charts.push(timeline(t, data));
    const co = document.getElementById("chart-companies");
    if (co && data.companies) charts.push(companies(co, data));
  }

  window.addEventListener("resize", () => charts.forEach((c) => c.resize()));
  window.matchMedia("(prefers-color-scheme: dark)").addEventListener("change", render);
  document.addEventListener("DOMContentLoaded", render);
  document.addEventListener("htmx:afterSettle", render);
  document.addEventListener("htmx:historyRestore", render);
})();
