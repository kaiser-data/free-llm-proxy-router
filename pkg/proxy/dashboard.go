package proxy

// dashboardHTML draws the metrics of /stats over time. It samples every 5
// seconds and keeps the last 120 samples in the tab (nothing is stored on the
// server), then builds a Vega-Lite spec per metric from its chart hint. Libraries come from jsDelivr at pinned versions; the page
// sends no credentials, so with proxy.auth_token set open /metrics directly
// instead (or a browser extension that adds the Authorization header).
const dashboardHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Router metrics</title>
<style>
  :root { color-scheme: light dark; --bg: #fff; --fg: #1b1b1f; --line: #d8d8de; }
  @media (prefers-color-scheme: dark) { :root { --bg: #16161a; --fg: #e8e8ee; --line: #34343c; } }
  body { margin: 0; padding: 16px; background: var(--bg); color: var(--fg); font: 15px/1.4 system-ui, sans-serif; }
  h1 { font-size: 1.2rem; margin: 0 0 4px; }
  #status { color: #888; font-size: .85rem; margin-bottom: 16px; }
  .card { border: 1px solid var(--line); border-radius: 8px; padding: 12px; margin-bottom: 16px; overflow-x: auto; }
  .card p { margin: 0 0 8px; color: #888; font-size: .85rem; }
</style>
<script src="https://cdn.jsdelivr.net/npm/vega@5.30.0"></script>
<script src="https://cdn.jsdelivr.net/npm/vega-lite@5.21.0"></script>
<script src="https://cdn.jsdelivr.net/npm/vega-embed@6.26.0"></script>
</head>
<body>
<h1>Router metrics</h1>
<div id="status">loading…</div>
<div id="charts"></div>
<script>
<script>
const MAX_SAMPLES = 120;      // 10 minutes at one sample per 5 s
const REFRESH_MS = 5000;
const samples = [];           // [{t: Date, metrics: [...from /stats]}]

const seriesLabel = s => Object.entries(s.labels || {}).map(([k, v]) => k + '=' + v).join(', ') || 'all';

// q-quantile from cumulative buckets [{le, count}], interpolated inside the bucket.
function quantile(buckets, p) {
  const n = buckets[buckets.length - 1].count;
  if (!n) return null;
  const target = p * n;
  let prev = 0, lo = 0;
  for (const b of buckets) {
    const hi = b.le === '+Inf' ? null : parseFloat(b.le);
    if (b.count >= target && b.count > prev) {
      return hi === null ? lo : lo + (hi - lo) * (target - prev) / (b.count - prev);
    }
    prev = b.count;
    if (hi !== null) lo = hi;
  }
  return lo;
}

// Rows over time for one metric, from the samples kept in this tab.
function rowsFor(name, type) {
  const rows = [];
  let prevByKey = null;
  for (const smp of samples) {
    const m = smp.metrics.find(x => x.name === name);
    if (!m) continue;
    const cur = {};
    for (const s of m.series) {
      const label = seriesLabel(s);
      cur[label] = s.value;
      if (type === 'counter') {
        if (prevByKey === null) continue;                         // need two samples for an increase
        rows.push({t: smp.t, series: label, value: Math.max(0, s.value - (prevByKey[label] || 0))});
      } else if (type === 'gauge') {
        rows.push({t: smp.t, series: label, value: s.value});
      } else if (type === 'histogram') {
        const p10 = quantile(s.buckets, 0.1);
        if (p10 === null) continue;
        rows.push({t: smp.t, series: label, p10, p50: quantile(s.buckets, 0.5), p90: quantile(s.buckets, 0.9)});
      } else if (type === 'stateset') {
        for (const [state, on] of Object.entries(s.states)) {
          rows.push({t: smp.t, series: label, row: label + ' · ' + state, value: on ? 1 : 0});
        }
      }
    }
    prevByKey = cur;
  }
  return rows;
}

function specFor(m) {
  const rows = rowsFor(m.name, m.type);
  if (!rows.length) return null;
  const unit = m.unit || '';
  const t = {field: 't', type: 'temporal', title: null};
  const series = {field: 'series', type: 'nominal', title: null};
  const spec = {
    $schema: 'https://vega.github.io/schema/vega-lite/v5.json',
    title: m.name + (unit ? ' (' + unit + ')' : ''),
    width: 520, height: 220, background: 'transparent',
    data: {values: rows},
  };
  const chart = m.chart;
  if (m.type === 'counter' || m.type === 'gauge') {
    const y = {field: 'value', type: 'quantitative', title: m.type === 'counter' ? 'per refresh' : (unit || 'value')};
    if (chart === 'bar') { spec.mark = 'bar'; spec.encoding = {x: t, y, color: series}; }
    else if (chart === 'heatmap') { spec.mark = 'rect'; spec.encoding = {x: t, y: series, color: y}; }
    else { spec.mark = {type: 'line', point: true}; spec.encoding = {x: t, y, color: series}; }
  } else if (m.type === 'histogram') {
    const y50 = {field: 'p50', type: 'quantitative', title: (unit || 'value') + ' (median)'};
    if (chart === 'band') {
      spec.layer = [
        {mark: {type: 'area', opacity: 0.25}, encoding: {x: t, y: {field: 'p10', type: 'quantitative', title: (unit || 'value') + ' (p10–p90, line = median)'}, y2: {field: 'p90'}, color: series}},
        {mark: 'line', encoding: {x: t, y: y50, color: series}},
      ];
    } else if (chart === 'bar') { spec.mark = 'bar'; spec.encoding = {x: t, y: y50, color: series}; }
    else if (chart === 'heatmap') { spec.mark = 'rect'; spec.encoding = {x: t, y: series, color: y50}; }
    else { spec.mark = {type: 'line', point: true}; spec.encoding = {x: t, y: y50, color: series}; }
  } else { // stateset: a grid of states over time
    spec.mark = 'rect';
    spec.encoding = {x: t, y: {field: 'row', type: 'nominal', title: null},
      color: {field: 'value', type: 'ordinal', scale: {domain: [0, 1]}, title: 'on'}};
  }
  return spec;
}

async function refresh() {
  const status = document.getElementById('status');
  try {
    const r = await fetch('/stats');
    if (!r.ok) throw new Error('/stats: HTTP ' + r.status);
    const stats = await r.json();
    samples.push({t: new Date(), metrics: stats.metrics});
    if (samples.length > MAX_SAMPLES) samples.shift();

    const dark = matchMedia('(prefers-color-scheme: dark)').matches;
    const root = document.getElementById('charts');
    root.replaceChildren();
    for (const m of stats.metrics) {
      const card = document.createElement('div');
      card.className = 'card';
      if (m.help) { const p = document.createElement('p'); p.textContent = m.help; card.appendChild(p); }
      const target = document.createElement('div');
      card.appendChild(target);
      root.appendChild(card);
      const spec = specFor(m);
      if (spec) await vegaEmbed(target, spec, {actions: false, theme: dark ? 'dark' : undefined});
      else target.textContent = 'no data yet (counters need two samples and a request in between)';
    }
    const dropped = stats.dropped_series ? ' · ' + stats.dropped_series + ' observations dropped by the cardinality guard' : '';
    status.textContent = 'updated ' + new Date().toLocaleTimeString() + ' · ' + samples.length +
      ' samples kept in this tab (lost on reload)' + dropped;
  } catch (e) {
    status.textContent = 'error: ' + e.message;
  }
}
refresh();
setInterval(refresh, REFRESH_MS);
</script>
</body>
</html>
`
