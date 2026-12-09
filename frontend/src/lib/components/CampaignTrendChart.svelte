<script>
	import { onMount, onDestroy, tick, untrack } from 'svelte';
	import { displayMode, showsSimulation } from '$lib/store/displayMode';
	let resizeObserver;

	// Theme detection for chart reactivity
	let isDarkMode = $state(false);

	// Check theme on mount and when it changes
	const checkTheme = () => {
		const newIsDarkMode = document.documentElement.classList.contains('dark');
		if (newIsDarkMode !== isDarkMode) {
			isDarkMode = newIsDarkMode;
			// Recreate chart when theme changes
			if (containerReady && chartData.length >= 2) {
				tick().then(() => createChart());
			}
		}
	};

	let {
		campaignStats = [],
		isLoading = false,
		onCampaignClick = (campaignId) => {},
		/** the x and y axis lines in dark mode, the admin blue unless set */
		axisColorDark = '#6887ea'
	} = $props();

	// the card surface of the stat tiles
	const card =
		'bg-white dark:bg-gray-900/80 rounded-lg shadow-md dark:shadow-none dark:ring-1 dark:ring-gray-600/30 transition-colors duration-200';


	// localStorage keys for persisting chart settings
	const VISIBLE_METRICS_KEY = 'campaignTrend.visibleMetrics';
	const TIME_RANGE_KEY = 'campaignTrend.selectedTimeRange';
	const TREND_N_KEY = 'campaignTrend.trendN';
	const MOVING_AVG_N_KEY = 'campaignTrend.movingAvgN';
	const LOG_SCALE_KEY = 'campaignTrend.useLogScale';
	const RELATIVE_METRICS_KEY = 'campaignTrend.useRelativeMetrics';
	const CHART_MODE_KEY = 'campaignTrend.chartMode';

	let chartContainer = $state.raw();
	let sizingContainer;
	let width = $state(300);
	// width the svg is drawn at, never wider than the chart container
	let chartWidth = 300;
	let height = 240; // Increased height for better label spacing
	let containerReady = $state(false);
	let tooltip = $state.raw();
	let tooltipTimeout;

	// User controls for N
	let trendN = $state(4);
	let movingAvgN = $state(4);
	let userHasSetTrendN = $state(false); // track if user has manually changed trendN
	let userHasSetMovingAvgN = $state(false); // track if user has manually changed movingAvgN

	// above this many campaigns the raw per campaign lines and markers turn into
	// visual noise, so the chart collapses to moving average lines only
	const DENSITY_THRESHOLD = 60;
	// lets the user bring the raw lines and markers back while above the threshold
	let showRawOverride = $state(false);

	// load saved trendN and movingAvgN from localStorage
	try {
		const storedTrendN = localStorage.getItem(TREND_N_KEY);
		if (storedTrendN !== null) {
			const parsed = Number(storedTrendN);
			if (!isNaN(parsed) && parsed > 0) {
				trendN = parsed;
				userHasSetTrendN = true;
			}
		}
	} catch (e) {
		// ignore errors
	}

	try {
		const storedMovingAvgN = localStorage.getItem(MOVING_AVG_N_KEY);
		if (storedMovingAvgN !== null) {
			const parsed = Number(storedMovingAvgN);
			if (!isNaN(parsed) && parsed > 0) {
				movingAvgN = parsed;
				userHasSetMovingAvgN = true;
			}
		}
	} catch (e) {
		// ignore errors
	}

	// legend visibility state - persisted in localstorage when possible
	const defaultVisibleMetrics = {
		openRate: true,
		clickRate: true,
		submissionRate: true,
		reportRate: true,
		'mavg-clickRate': false,
		'mavg-submissionRate': false,
		'mavg-reportRate': false
	};
	let visibleMetrics = $state.raw();
	try {
		const stored = localStorage.getItem(VISIBLE_METRICS_KEY);
		visibleMetrics = stored ? JSON.parse(stored) : { ...defaultVisibleMetrics };
	} catch (e) {
		visibleMetrics = { ...defaultVisibleMetrics };
	}

	// Responsive margins based on container width
	// on narrow screens the legend goes under the plot in two columns
	const compactLegend = $derived(width < 520);
	// the rates above the chart name and toggle the main lines, so the legend
	// in the chart is drawn only to name the moving average lines
	const showLegend = $derived(showMovingAvg);
	const margin = $derived({
		top: 15,
		right: !showLegend ? 32 : compactLegend ? 16 : Math.min(180, Math.max(160, width * 0.28)),
		bottom: 50, // Increased bottom margin for better label spacing
		left: 50
	});


	let xScale, yScale;
	let useLogScale = $state(false);
	let useRelativeMetrics = $state(false);
	// 'phishing' shows the read/click/submission/report funnel, 'training' shows the
	// awareness training funnel. Only offered when training campaigns exist.
	let chartMode = $state('phishing');

	// load saved settings from localStorage
	try {
		const storedLogScale = localStorage.getItem(LOG_SCALE_KEY);
		if (storedLogScale !== null) {
			useLogScale = storedLogScale === 'true';
		}
	} catch (e) {
		// ignore errors
	}

	try {
		const storedRelativeMetrics = localStorage.getItem(RELATIVE_METRICS_KEY);
		if (storedRelativeMetrics !== null) {
			useRelativeMetrics = storedRelativeMetrics === 'true';
		}
	} catch (e) {
		// ignore errors
	}

	try {
		const storedChartMode = localStorage.getItem(CHART_MODE_KEY);
		if (storedChartMode === 'training' || storedChartMode === 'phishing') {
			chartMode = storedChartMode;
		}
	} catch (e) {
		// ignore errors
	}

	// the training mode is only meaningful when there are training campaigns,
	// and training is part of phishing simulation, so red team mode leaves it out
	const hasTraining = $derived(
		showsSimulation($displayMode) && (campaignStats || []).some((s) => s.isTraining)
	);

	// Time range filter for campaigns
	const timeRanges = [
		{ label: 'Last 3 months', value: '3' },
		{ label: 'Last 6 months', value: '6' },
		{ label: 'Last 12 months', value: '12' },
		{ label: 'Last 24 months', value: '24' },
		{ label: 'Last 36 months', value: '36' }
	];
	let selectedTimeRange = $state('12'); // default to last 12 months

	// load saved time range from localStorage
	try {
		const storedTimeRange = localStorage.getItem(TIME_RANGE_KEY);
		if (storedTimeRange !== null && timeRanges.some((r) => r.value === storedTimeRange)) {
			selectedTimeRange = storedTimeRange;
		}
	} catch (e) {
		// ignore errors
	}

	// Filtered campaigns based on selected time range (using sendStartAt)
	const filteredCampaignStats = $derived.by(() => {
		if (!campaignStats || campaignStats.length === 0) return [];
		const range = Number(selectedTimeRange);
		const now = new Date();
		const cutoff = new Date(now.getFullYear(), now.getMonth() - range + 1, 1);
		return campaignStats.filter((c) => {
			// filter out stats with no dates (data integrity issue)
			if (!c.campaignStartDate && !c.createdAt) {
				console.warn('Filtering out campaign stat with missing dates:', c);
				return false;
			}
			const startDate = c.campaignStartDate ? new Date(c.campaignStartDate) : new Date(c.createdAt);
			return startDate >= cutoff;
		});
	});

	// a metric with a `mavg` also renders a dashed moving-average line and legend toggle
	const phishingMetrics = [
		{
			key: 'openRate',
			label: 'Read Rate',
			color: '#4cb5b5',
			suffix: '%',
			mavg: { color: '#7fd3d3', label: 'Read MA' }
		},
		{
			key: 'clickRate',
			label: 'Click Rate',
			color: '#f96dcf',
			suffix: '%',
			mavg: { color: '#eea5fa', label: 'Click MA' }
		},
		{
			key: 'submissionRate',
			label: 'Submission Rate',
			color: '#f42e41',
			suffix: '%',
			mavg: { color: '#ff6a91', label: 'Submit MA' }
		},
		{
			key: 'reportRate',
			label: 'Report Rate',
			color: '#2c3e50',
			suffix: '%',
			mavg: { color: '#7b8a9a', label: 'Report MA' }
		}
	];
	const trainingMetrics = [
		{
			key: 'startedRate',
			label: 'Started Rate',
			color: '#5b93e6',
			suffix: '%',
			mavg: { color: '#93c5fd', label: 'Started MA' }
		},
		{
			key: 'completionRate',
			label: 'Completion Rate',
			color: '#2fa968',
			suffix: '%',
			mavg: { color: '#69e1ab', label: 'Completed MA' }
		}
	];
	const allMetrics = [...phishingMetrics, ...trainingMetrics];
	// the reported token, lighter in dark mode like the Reported tiles
	const reportColors = $derived(
		isDarkMode ? { color: '#cbd5e1', mavg: '#94a3b8' } : { color: '#2c3e50', mavg: '#7b8a9a' }
	);
	// red team operators rarely see the target's reports, so a report rate of 0
	// would read as nobody reported. Red team mode shows it only once there is data
	const showReportRate = $derived(
		showsSimulation($displayMode) || chartData.some((d) => d.reportRate > 0)
	);
	const metrics = $derived(
		(chartMode === 'training' ? trainingMetrics : phishingMetrics)
			.filter((m) => m.key !== 'reportRate' || showReportRate)
			.map((m) =>
				m.key === 'reportRate'
					? { ...m, color: reportColors.color, mavg: { ...m.mavg, color: reportColors.mavg } }
					: m
			)
	);

	// toggle metric visibility (reassign to trigger svelte reactivity and persist)
	function toggleMetric(metricKey) {
		visibleMetrics = { ...visibleMetrics, [metricKey]: !visibleMetrics[metricKey] };
		if (containerReady) {
			createChart();
		}
	}

	// --- Trendline stats for last N campaigns (user selectable) ---
	const trendStats = $derived.by(() => {
		const n = Math.min(trendN, chartData.length);
		if (n === 0) return null;
		const slice = chartData.slice(-n);
		const avg = (key) => slice.reduce((sum, d) => sum + (d[key] || 0), 0) / n;
		const out = { n };
		for (const m of metrics) {
			out[m.key] = avg(m.key);
		}
		return out;
	});


	// moving average lines and their legend entries, off until turned on in
	// the chart options
	const SHOW_MAVG_KEY = 'campaignTrend.showMovingAvg';
	let showMovingAvg = $state(false);
	try {
		showMovingAvg = localStorage.getItem(SHOW_MAVG_KEY) === 'true';
	} catch (e) {
		// ignore errors
	}
	const setShowMovingAvg = (on) => {
		showMovingAvg = on;
		// turning it on shows the average of every metric
		if (on) {
			const next = { ...visibleMetrics };
			for (const m of allMetrics) next[`mavg-${m.key}`] = true;
			visibleMetrics = next;
		}
		try {
			localStorage.setItem(SHOW_MAVG_KEY, String(on));
		} catch (e) {
			// ignore errors
		}
	};
	// the options that change how the chart is drawn
	let showOptions = $state(false);

	// --- Force chart rerender ---
	const chartKey = $derived(
		chartData
			.map((d) => d.name + (d.date instanceof Date ? d.date.toISOString() : d.date))
			.join('-')
	);

	// --- Data processing ---
	function processData(stats, useRelativeMetrics, mode) {
		// phishing and training campaigns are different sets with different funnels,
		// so the chart shows one at a time based on the selected mode
		const wantTraining = mode === 'training';
		const sortedStats = [...(stats || [])]
			.filter((stat) => stat.campaignClosedAt && !!stat.isTraining === wantTraining)
			.sort(
				(a, b) => new Date(a.campaignClosedAt).getTime() - new Date(b.campaignClosedAt).getTime()
			);

		// calculate percentage with one decimal place
		function pct(n, d) {
			return d > 0 ? Math.round((n / d) * 1000) / 10 : 0;
		}

		return sortedStats.map((stat, index) => {
			const base = {
				index: index + 1,
				date: stat.campaignClosedAt ? new Date(stat.campaignClosedAt) : null,
				name: stat.campaignName || `Campaign ${index + 1}`,
				campaignId: stat.campaignId,
				totalRecipients: stat.totalRecipients
			};
			if (wantTraining) {
				return {
					...base,
					startedRate: pct(stat.trainingStarted, stat.totalRecipients),
					completionRate: useRelativeMetrics
						? pct(stat.trainingCompleted, stat.trainingStarted)
						: pct(stat.trainingCompleted, stat.totalRecipients)
				};
			}
			return {
				...base,
				openRate: pct(stat.trackingPixelLoaded, stat.totalRecipients),
				clickRate: useRelativeMetrics
					? pct(stat.websiteVisits, stat.trackingPixelLoaded)
					: pct(stat.websiteVisits, stat.totalRecipients),
				submissionRate: useRelativeMetrics
					? pct(stat.dataSubmissions, stat.websiteVisits)
					: pct(stat.dataSubmissions, stat.totalRecipients),
				reportRate: pct(stat.reported, stat.totalRecipients)
			};
		});
	}

	// Use filtered campaign stats based on selected time range, relative metrics and mode
	const chartData = $derived(processData(filteredCampaignStats, useRelativeMetrics, chartMode));

	// too many campaigns to read individually, so raw lines and markers are
	// available to turn back on but off by default
	const densePossible = $derived(chartData.length > DENSITY_THRESHOLD);
	// when true the chart shows only the smoothed moving average lines
	const maOnlyMode = $derived(densePossible && !showRawOverride);

	function createChart() {
		if (!chartContainer || chartData.length < 2) return;
		chartWidth = Math.min(width, chartContainer.clientWidth || width);

		// Remove all children (safer than innerHTML)
		while (chartContainer.firstChild) {
			chartContainer.removeChild(chartContainer.firstChild);
		}

		const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
		svg.setAttribute('width', '100%');
		const svgHeight = height + compactLegendHeight();
		svg.setAttribute('height', svgHeight.toString());
		svg.setAttribute(
			'viewBox',
			`0 0 ${chartWidth} ${svgHeight}`
		);
		svg.setAttribute('preserveAspectRatio', 'xMidYMid meet');
		svg.style.maxWidth = '100%';
		svg.style.width = '100%';
		svg.style.overflow = 'hidden';
		svg.style.display = 'block';
		svg.setAttribute('class', 'campaign-trend-chart');
		chartContainer.appendChild(svg);

		// Add dark background rectangle
		const bgRect = document.createElementNS('http://www.w3.org/2000/svg', 'rect');
		bgRect.setAttribute('width', '100%');
		bgRect.setAttribute('height', '100%');
		// the card behind the chart shows through
		bgRect.setAttribute('fill', 'none');
		svg.appendChild(bgRect);

		const xExtent = [0, chartData.length - 1];
		// Map 0-100% directly to chart boundaries so 0% aligns with X-axis
		const yExtent = [0, 100];

		xScale = createLinearScale(xExtent, [margin.left, chartWidth - margin.right]);
		yScale = useLogScale
			? createLogScale(yExtent, [height - margin.bottom, margin.top])
			: createLinearScale(yExtent, [height - margin.bottom, margin.top]);

		createGridLines(svg);
		createAxes(svg);

		if (maOnlyMode) {
			// only the smoothed lines, one per metric that is toggled on. the main
			// series toggle drives visibility since the raw lines are not drawn
			metrics.forEach((metric) => {
				if (metric.mavg) {
					createMovingAverageLine(svg, metric, movingAvgN);
				}
			});
		} else {
			metrics.forEach((metric) => {
				createLine(svg, metric);
				// Hide line if not visible
				if (!visibleMetrics[metric.key]) {
					const lines = svg.querySelectorAll(`.main-line-${metric.key}`);
					lines.forEach((line) => {
						if (line instanceof HTMLElement) line.style.display = 'none';
					});
				}
			});
			// draw the moving average for any metric that supports one and is toggled on
			metrics.forEach((metric) => {
				if (showMovingAvg && metric.mavg && visibleMetrics[`mavg-${metric.key}`]) {
					createMovingAverageLine(svg, metric, movingAvgN);
				}
			});
			metrics.forEach((metric) => {
				createDataPoints(svg, metric);
				// Hide data points if not visible
				if (!visibleMetrics[metric.key]) {
					const points = svg.querySelectorAll(`[data-metric="${metric.key}"]`);
					const glows = svg.querySelectorAll(`.chart-point-glow-${metric.key}`);
					points.forEach((point) => {
						if (point instanceof HTMLElement) point.style.display = 'none';
					});
					glows.forEach((glow) => {
						if (glow instanceof HTMLElement) glow.style.display = 'none';
					});
				}
			});
		}
		if (showLegend) {
			createLegend(svg, svg);
		}
		createTooltip(svg, svg.querySelectorAll('.chart-point'));

		// Add hover listeners for legend enhancement
		setupLegendHover(svg);

		// apply stored visibility to DOM elements after chart rebuilt
		// ensures user toggles remain applied even after hover interactions and data refreshes
		if (typeof applyVisibility === 'function') {
			applyVisibility(svg);
		}
	}

	// Calculate moving average for a metric, window N (default 4, min 3)
	function getMovingAverageData(metricKey, windowN = 4) {
		const result = [];
		for (let i = 0; i < chartData.length; i++) {
			const n = Math.min(windowN, i + 1);
			let sum = 0;
			for (let j = i - n + 1; j <= i; j++) {
				sum += chartData[j][metricKey] || 0;
			}
			result.push(sum / n);
		}
		return result;
	}

	// Draw moving average line for a metric
	function createMovingAverageLine(svg, metric, windowN = 4) {
		if (chartData.length < 2) return;
		const movingAvg = getMovingAverageData(metric.key, windowN);
		const path = document.createElementNS('http://www.w3.org/2000/svg', 'path');
		let pathData = '';
		let started = false;
		movingAvg.forEach((val, i) => {
			if (val === null) return;
			const x = xScale(i);
			// Clamp values to 0-100 range to prevent lines from going outside chart bounds
			const clampedValue = Math.max(0, Math.min(100, val));
			const y = yScale(clampedValue);
			if (!started) {
				pathData += `M ${x} ${y}`;
				started = true;
			} else {
				pathData += ` L ${x} ${y}`;
			}
		});
		if (started) {
			path.setAttribute('d', pathData);
			path.setAttribute('fill', 'none');
			if (maOnlyMode) {
				// the only mark on the chart, so it reads as a primary solid line
				// in the metric color to match the stat tiles and legend
				path.setAttribute('stroke', metric.color);
				path.setAttribute('stroke-width', '2.5');
				path.setAttribute('stroke-linecap', 'round');
				path.setAttribute('stroke-linejoin', 'round');
				path.setAttribute('opacity', '1');
			} else {
				// a secondary overlay on top of the raw line, so lighter and dashed
				const avgColor = (metric.mavg && metric.mavg.color) || metric.color;
				path.setAttribute('stroke', avgColor);
				path.setAttribute('stroke-width', '1.2');
				path.setAttribute('stroke-dasharray', '6,4');
				path.setAttribute('opacity', '0.95');
			}
			path.setAttribute('class', `moving-average-line moving-average-${metric.key}`);
			svg.appendChild(path);
		}
	}

	function createLinearScale(domain, range) {
		const [d0, d1] = domain;
		const [r0, r1] = range;
		const k = (r1 - r0) / (d1 - d0 || 1);
		return (value) => r0 + k * (value - d0);
	}

	// log scale for y axis (clamps to min > 0)
	function createLogScale(domain, range) {
		const [d0, d1] = domain;
		const [r0, r1] = range;
		// clamp minimum to 0.5 to avoid wasting space on very low values
		const min = Math.max(d0, 0.5);
		const logd0 = Math.log10(min);
		const logd1 = Math.log10(d1);
		const k = (r1 - r0) / (logd1 - logd0 || 1);
		return (value) => {
			const v = Math.max(value, 0.5);
			return r0 + k * (Math.log10(v) - logd0);
		};
	}

	function createGridLines(svg) {
		// Create subtle gradient for grid lines
		const defs = document.createElementNS('http://www.w3.org/2000/svg', 'defs');
		const gradient = document.createElementNS('http://www.w3.org/2000/svg', 'linearGradient');
		gradient.setAttribute('id', 'gridGradient');
		gradient.setAttribute('x1', '0%');
		gradient.setAttribute('x2', '100%');

		const stop1 = document.createElementNS('http://www.w3.org/2000/svg', 'stop');
		stop1.setAttribute('offset', '0%');
		stop1.setAttribute(
			'stop-color',
			document.documentElement.classList.contains('dark') ? '#1f2937' : '#f8f9fa'
		);
		stop1.setAttribute('stop-opacity', '0.3');

		const stop2 = document.createElementNS('http://www.w3.org/2000/svg', 'stop');
		stop2.setAttribute('offset', '50%');
		stop2.setAttribute(
			'stop-color',
			document.documentElement.classList.contains('dark') ? '#374151' : '#e9ecef'
		);
		stop2.setAttribute('stop-opacity', '0.4');

		const stop3 = document.createElementNS('http://www.w3.org/2000/svg', 'stop');
		stop3.setAttribute('offset', '100%');
		stop3.setAttribute(
			'stop-color',
			document.documentElement.classList.contains('dark') ? '#1f2937' : '#f8f9fa'
		);
		stop3.setAttribute('stop-opacity', '0.3');

		gradient.appendChild(stop1);
		gradient.appendChild(stop2);
		gradient.appendChild(stop3);
		defs.appendChild(gradient);
		svg.appendChild(defs);

		// horizontal percentage reference lines
		// use logarithmic tick values when log scale is enabled for better distribution
		// starts at 0.5 to match the clamped log scale minimum
		const tickValues = useLogScale
			? [0.5, 1, 2, 5, 10, 20, 30, 50, 70, 100]
			: [0, 20, 40, 60, 80, 100];

		tickValues.forEach((value) => {
			const y = yScale(value);
			// skip if y is out of bounds
			if (y < margin.top || y > height - margin.bottom) return;
			const line = document.createElementNS('http://www.w3.org/2000/svg', 'line');
			line.setAttribute('x1', margin.left.toString());
			line.setAttribute('x2', (chartWidth - margin.right).toString());
			line.setAttribute('y1', y.toString());
			line.setAttribute('y2', y.toString());
			line.setAttribute(
				'stroke',
				document.documentElement.classList.contains('dark') ? '#4b5563' : '#E5E7EB'
			);
			line.setAttribute('stroke-width', '1');
			line.setAttribute('opacity', '0.4');
			svg.appendChild(line);
		});
	}

	function createAxes(svg) {
		const yAxis = document.createElementNS('http://www.w3.org/2000/svg', 'line');
		yAxis.setAttribute('x1', margin.left.toString());
		yAxis.setAttribute('x2', margin.left.toString());
		yAxis.setAttribute('y1', margin.top.toString());
		yAxis.setAttribute('y2', (height - margin.bottom).toString());
		yAxis.setAttribute(
			'stroke',
			document.documentElement.classList.contains('dark') ? axisColorDark : '#6B7280'
		);
		yAxis.setAttribute('stroke-width', '2');
		svg.appendChild(yAxis);

		const xAxis = document.createElementNS('http://www.w3.org/2000/svg', 'line');
		xAxis.setAttribute('x1', margin.left.toString());
		xAxis.setAttribute('x2', (chartWidth - margin.right).toString());
		xAxis.setAttribute('y1', (height - margin.bottom).toString());
		xAxis.setAttribute('y2', (height - margin.bottom).toString());
		xAxis.setAttribute(
			'stroke',
			document.documentElement.classList.contains('dark') ? axisColorDark : '#6B7280'
		);
		xAxis.setAttribute('stroke-width', '2');
		svg.appendChild(xAxis);

		// use logarithmic tick values when log scale is enabled for better distribution
		// starts at 0.5 to match the clamped log scale minimum
		const axisTickValues = useLogScale
			? [0.5, 1, 2, 5, 10, 20, 30, 50, 70, 100]
			: [0, 20, 40, 60, 80, 100];

		axisTickValues.forEach((value) => {
			const y = yScale(value);
			// skip if y is out of bounds
			if (y < margin.top || y > height - margin.bottom) return;
			const text = document.createElementNS('http://www.w3.org/2000/svg', 'text');
			text.setAttribute('x', (margin.left - 10).toString());
			text.setAttribute('y', (y - 2).toString());
			text.setAttribute('text-anchor', 'end');
			text.setAttribute('font-size', useLogScale ? '9' : '11');
			text.setAttribute(
				'fill',
				document.documentElement.classList.contains('dark') ? '#e5e7eb' : '#6B7280'
			);
			text.setAttribute('font-weight', '500');
			text.setAttribute('alignment-baseline', 'middle');
			// format small values without trailing zeros
			text.textContent = value < 1 ? `${value}%` : `${Math.round(value)}%`;
			svg.appendChild(text);
		});

		// on narrow charts only some date labels are drawn so they do not overlap
		const plotWidth = Math.max(1, chartWidth - margin.left - margin.right);
		const labelStep = Math.max(1, Math.ceil((chartData.length * 40) / plotWidth));
		// short ranges show day and month, longer ranges month and year
		const times = chartData
			.map((d) => (d.date instanceof Date ? d.date.getTime() : NaN))
			.filter((t) => !isNaN(t));
		const spanDays = times.length ? (Math.max(...times) - Math.min(...times)) / 86400000 : 0;
		const labelFormat =
			spanDays < 60 ? { day: 'numeric', month: 'short' } : { month: 'short', year: '2-digit' };
		// the last point always gets a label, the step label before it is dropped when too close
		const lastIndex = chartData.length - 1;
		const lastStepIndex = lastIndex - (lastIndex % labelStep);
		const dropLastStep = lastStepIndex !== lastIndex && lastIndex - lastStepIndex < labelStep * 0.6;
		let lastLabel = '';
		chartData.forEach((d, i) => {
			if (i !== lastIndex && i % labelStep !== 0) return;
			if (dropLastStep && i === lastStepIndex && i !== 0) return;
			if (d.date instanceof Date && !isNaN(d.date.getTime())) {
				const label = d.date.toLocaleDateString(undefined, labelFormat);
				if (label === lastLabel) return;
				lastLabel = label;
				const x = xScale(i);
				const text = document.createElementNS('http://www.w3.org/2000/svg', 'text');
				text.setAttribute('x', x.toString());
				text.setAttribute('y', (height - margin.bottom + 25).toString());
				text.setAttribute('text-anchor', 'middle');
				text.setAttribute('font-size', '11');
				text.setAttribute(
					'fill',
					document.documentElement.classList.contains('dark') ? '#f3f4f6' : '#000'
				);
				text.setAttribute('alignment-baseline', 'middle');
				const labelSpan = document.createElementNS('http://www.w3.org/2000/svg', 'tspan');
				labelSpan.setAttribute('x', x.toString());
				labelSpan.setAttribute('dy', '0');
				labelSpan.textContent = label;
				text.appendChild(labelSpan);

				svg.appendChild(text);
			}
		});
	}

	function createLine(svg, metric) {
		if (chartData.length < 2) return;
		const path = document.createElementNS('http://www.w3.org/2000/svg', 'path');
		let pathData = '';
		chartData.forEach((d, i) => {
			const x = xScale(i);
			// Clamp values to 0-100 range to prevent lines from going outside chart bounds
			const clampedValue = Math.max(0, Math.min(100, d[metric.key] || 0));
			const y = yScale(clampedValue);
			if (i === 0) {
				pathData += `M ${x} ${y}`;
			} else {
				pathData += ` L ${x} ${y}`;
			}
		});
		path.setAttribute('d', pathData);
		path.setAttribute('fill', 'none');
		path.setAttribute('stroke', metric.color);
		path.setAttribute('stroke-width', '3');
		path.setAttribute('stroke-linecap', 'round');
		path.setAttribute('stroke-linejoin', 'round');
		path.setAttribute('class', `main-line main-line-${metric.key}`);
		svg.appendChild(path);
	}

	function createDataPoints(svg, metric) {
		chartData.forEach((point, i) => {
			const x = xScale(i);
			// Clamp values to 0-100 range to prevent points from going outside chart bounds
			const clampedValue = Math.max(0, Math.min(100, point[metric.key] || 0));
			const y = yScale(clampedValue);

			// Glow circle rendered behind main point
			const glow = document.createElementNS('http://www.w3.org/2000/svg', 'circle');
			glow.setAttribute('cx', x.toString());
			glow.setAttribute('cy', y.toString());
			glow.setAttribute('r', '8');
			glow.setAttribute('fill', metric.color);
			glow.setAttribute('opacity', '0.2');
			glow.setAttribute('class', `chart-point-glow chart-point-glow-${metric.key}`);
			glow.setAttribute('data-index', i.toString());
			glow.style.pointerEvents = 'none';
			svg.appendChild(glow);

			// Main circle
			const circle = document.createElementNS('http://www.w3.org/2000/svg', 'circle');
			circle.setAttribute('cx', x.toString());
			circle.setAttribute('cy', y.toString());
			circle.setAttribute('r', '5');
			circle.setAttribute('fill', '#ffffff');
			circle.setAttribute('stroke', metric.color);
			circle.setAttribute('stroke-width', '3');
			circle.setAttribute('class', 'chart-point');
			circle.setAttribute('data-index', i.toString());
			circle.setAttribute('data-metric', metric.key);
			circle.style.filter = 'drop-shadow(0 2px 4px rgba(0,0,0,0.15))';
			circle.style.cursor = point.campaignId ? 'pointer' : 'default';
			svg.appendChild(circle);

			// click handler for navigation to campaign
			if (point.campaignId) {
				circle.addEventListener('click', (e) => {
					e.stopPropagation();
					onCampaignClick(point.campaignId);
				});
			}

			// per-point hover listeners to control only the matching glow element.
			// this avoids affecting adjacent points while keeping the original hover UX.
			circle.addEventListener('mouseenter', () => {
				try {
					const glow = svg.querySelector(`.chart-point-glow-${metric.key}[data-index="${i}"]`);
					if (glow) {
						glow.setAttribute('r', '12');
						glow.style.opacity = '0.4';
					}
				} catch (e) {
					// ignore
				}
			});
			circle.addEventListener('mouseleave', () => {
				try {
					const glow = svg.querySelector(`.chart-point-glow-${metric.key}[data-index="${i}"]`);
					if (glow) {
						glow.setAttribute('r', '8');
						glow.style.opacity = '0.2';
					}
				} catch (e) {
					// ignore
				}
			});
		});
	}

	function applyVisibility(svg) {
		if (maOnlyMode) {
			// only moving average lines are drawn, each driven by its main toggle
			metrics.forEach((metric) => {
				const lines = svg.querySelectorAll(`.moving-average-${metric.key}`);
				lines.forEach((line) => {
					line.style.display = visibleMetrics[metric.key] ? 'block' : 'none';
					line.classList.remove('line-enhanced', 'line-faded');
				});
			});
			return;
		}
		// enforce visibility state for all chart elements based on visibleMetrics
		const allMainLines = svg.querySelectorAll('.main-line');
		const allMovingAvgLines = svg.querySelectorAll('.moving-average-line');
		const allDataPoints = svg.querySelectorAll('.chart-point');
		const allGlowPoints = svg.querySelectorAll('.chart-point-glow');

		allMainLines.forEach((line) => {
			const metricKey = line.classList.toString().match(/main-line-(\w+)/)?.[1];
			if (metricKey && visibleMetrics[metricKey]) {
				line.style.display = 'block';
			} else {
				line.style.display = 'none';
			}
			line.classList.remove('line-enhanced', 'line-faded');
		});

		// handle moving average lines by metric keys to avoid matching the 'moving-average-line' token
		metrics.forEach((metric) => {
			const lines = svg.querySelectorAll(`.moving-average-${metric.key}`);
			lines.forEach((line) => {
				if (visibleMetrics[`mavg-${metric.key}`]) {
					line.style.display = 'block';
				} else {
					line.style.display = 'none';
				}
				line.classList.remove('line-enhanced', 'line-faded');
			});
		});

		allDataPoints.forEach((point) => {
			const metricKey = point.getAttribute('data-metric');
			if (metricKey && visibleMetrics[metricKey]) {
				point.style.display = 'block';
				point.style.opacity = '';
			} else {
				point.style.display = 'none';
			}
		});

		allGlowPoints.forEach((glow) => {
			const metricKey = glow.classList.toString().match(/chart-point-glow-(\w+)/)?.[1];
			if (metricKey && visibleMetrics[metricKey]) {
				glow.style.display = 'block';
				glow.style.opacity = '';
			} else {
				glow.style.display = 'none';
			}
		});
	}

	// flat list of legend items (main and moving averages)
	function buildLegendItems() {
		const legendItems = [];
		metrics.forEach((metric) => {
			// in moving average only mode the drawn line is the average, so the entry
			// carries the MA name to avoid reading as the raw per campaign rate
			const mainLabel = maOnlyMode && metric.mavg ? metric.mavg.label : metric.label;
			legendItems.push({
				type: 'main',
				key: metric.key,
				label: mainLabel,
				color: metric.color,
				class: `legend-line legend-${metric.key}`,
				labelClass: `legend-label legend-${metric.key}`,
				dataMetric: metric.key,
				strokeWidth: 3,
				strokeDasharray: null,
				opacity: 1
			});
			// in moving average only mode the raw lines are gone, so a separate MA
			// entry per metric would just double the legend
			if (metric.mavg && !maOnlyMode && showMovingAvg) {
				legendItems.push({
					type: 'mavg',
					key: metric.key,
					label: metric.mavg.label,
					color: metric.mavg.color,
					// the light MA colors are hard to read as text, so the label keeps the series color
					textColor: metric.color,
					class: `legend-line legend-mavg legend-mavg-${metric.key}`,
					labelClass: `legend-label legend-mavg legend-mavg-${metric.key}`,
					dataMetric: `mavg-${metric.key}`,
					strokeWidth: 1.2,
					strokeDasharray: '6,4',
					opacity: 0.95
				});
			}
		});
		return legendItems;
	}

	// rows of the legend when it sits under the plot
	const legendRowHeight = 18;
	const compactLegendHeight = () =>
		compactLegend && showLegend ? Math.ceil(buildLegendItems().length / 2) * legendRowHeight + 12 : 0;

	function createLegend(svg, svgRoot) {
		const legendY = margin.top + 5;
		const legendX = chartWidth - margin.right + 10;
		const legendSpacing = legendRowHeight;
		const colWidth = Math.max(120, (chartWidth - margin.left - margin.right) / 2);

		const legendItems = buildLegendItems();

		legendItems.forEach((item, i) => {
			const y = compactLegend
				? height + 4 + Math.floor(i / 2) * legendSpacing
				: legendY + i * legendSpacing;
			const x = compactLegend ? margin.left - 30 + (i % 2) * colWidth : legendX;

			// Create clickable group for legend item
			const group = document.createElementNS('http://www.w3.org/2000/svg', 'g');
			group.setAttribute('class', 'legend-item');
			group.setAttribute('data-metric', item.dataMetric);
			group.style.cursor = 'pointer';

			const isVisible = visibleMetrics[item.dataMetric];
			const opacity = isVisible ? '1' : '0.45';

			const line = document.createElementNS('http://www.w3.org/2000/svg', 'line');
			line.setAttribute('x1', x.toString());
			line.setAttribute('x2', (x + 18).toString());
			line.setAttribute('y1', y.toString());
			line.setAttribute('y2', y.toString());
			line.setAttribute('stroke', item.color);
			line.setAttribute('stroke-width', item.strokeWidth.toString());
			if (item.strokeDasharray) line.setAttribute('stroke-dasharray', item.strokeDasharray);
			line.setAttribute('opacity', opacity);
			line.setAttribute('class', item.class);

			const text = document.createElementNS('http://www.w3.org/2000/svg', 'text');
			text.setAttribute('x', (x + 24).toString());
			text.setAttribute('y', y.toString());
			text.setAttribute('font-size', '11');
			text.setAttribute('font-weight', '500');
			// hidden series get gray text so the entry reads as off, not as faded color
			text.setAttribute('fill', isVisible ? item.textColor || item.color : '#9ca3af');
			text.setAttribute('alignment-baseline', 'middle');
			text.setAttribute('class', item.labelClass);
			text.textContent = item.label;

			group.appendChild(line);
			group.appendChild(text);

			// Add click handler for toggling
			group.addEventListener('click', () => {
				toggleMetric(item.dataMetric);
			});

			svg.appendChild(group);
		});
	}

	// Enhance line on legend hover
	function setupLegendHover(svg) {
		const legendItems = svg.querySelectorAll('.legend-item');
		const allMainLines = svg.querySelectorAll('.main-line');
		const allMovingAvgLines = svg.querySelectorAll('.moving-average-line');
		const allDataPoints = svg.querySelectorAll('.chart-point');
		const allGlowPoints = svg.querySelectorAll('.chart-point-glow');

		legendItems.forEach((item) => {
			item.addEventListener('mouseenter', (e) => {
				const hoveredMetric = e.currentTarget.getAttribute('data-metric');

				// Show all lines with faded opacity first
				allMainLines.forEach((line) => {
					const metricKey = line.classList.toString().match(/main-line-(\w+)/)?.[1];
					if (metricKey && visibleMetrics[metricKey]) {
						line.style.display = 'block';
					}
					line.classList.add('line-faded');
					line.classList.remove('line-enhanced');
				});
				allMovingAvgLines.forEach((line) => {
					line.classList.add('line-faded');
					line.classList.remove('line-enhanced');
				});
				allDataPoints.forEach((point) => {
					const metricKey = point.getAttribute('data-metric');
					if (metricKey && visibleMetrics[metricKey]) {
						point.style.display = 'block';
						point.style.opacity = '0.2';
					}
				});
				allGlowPoints.forEach((glow) => {
					const metricKey = glow.classList.toString().match(/chart-point-glow-(\w+)/)?.[1];
					if (metricKey && visibleMetrics[metricKey]) {
						glow.style.display = 'block';
						glow.style.opacity = '0.04';
					}
				});

				// Enhance only the hovered metric
				if (hoveredMetric.startsWith('mavg-')) {
					const baseMetric = hoveredMetric.replace('mavg-', '');
					allMovingAvgLines.forEach((line) => {
						if (line.classList.contains(`moving-average-${baseMetric}`)) {
							line.style.display = 'block';
							line.classList.add('line-enhanced');
							line.classList.remove('line-faded');
						}
					});
				} else {
					allMainLines.forEach((line) => {
						if (line.classList.contains(`main-line-${hoveredMetric}`)) {
							line.style.display = 'block';
							line.classList.add('line-enhanced');
							line.classList.remove('line-faded');
						}
					});
					if (maOnlyMode) {
						// the hovered metric is drawn as its moving average line here
						allMovingAvgLines.forEach((line) => {
							if (line.classList.contains(`moving-average-${hoveredMetric}`)) {
								line.style.display = 'block';
								line.classList.add('line-enhanced');
								line.classList.remove('line-faded');
							}
						});
					}
					// Show and enhance data points for the hovered metric
					allDataPoints.forEach((point) => {
						if (point.getAttribute('data-metric') === hoveredMetric) {
							point.style.display = 'block';
							point.style.opacity = '1';
						}
					});
					allGlowPoints.forEach((glow) => {
						if (glow.classList.contains(`chart-point-glow-${hoveredMetric}`)) {
							glow.style.display = 'block';
							glow.style.opacity = '0.2';
						}
					});
				}
			});

			item.addEventListener('mouseleave', () => {
				// restore visibility based on persisted visibleMetrics
				if (typeof applyVisibility === 'function') {
					applyVisibility(svg);
				}
			});
		});
	}

	function showTooltip(event, data, index, metricKey) {
		if (!tooltip || !data) return;

		// clear any pending hide
		if (tooltipTimeout) clearTimeout(tooltipTimeout);

		// show tooltip
		tooltip.style.display = 'block';
		tooltip.style.width = '320px';

		// glow handled by per-point listeners; no programmatic highlight here

		// use requestAnimationFrame for positioning similar to EventTimeline
		requestAnimationFrame(() => {
			// get cursor position relative to the chart container
			const containerRect = chartContainer.getBoundingClientRect();
			const x = event.clientX - containerRect.left;
			const y = event.clientY - containerRect.top;

			const tooltipWidth = 320;
			const containerWidth = chartContainer.offsetWidth;
			const leftPosition = x + 25; // increased offset to avoid cursor
			const rightEdge = leftPosition + tooltipWidth;

			// better positioning logic - more balanced positioning
			let adjustedLeft;
			if (rightEdge > containerWidth - 20) {
				// position to the left with some offset, not too far
				adjustedLeft = x - tooltipWidth - 15; // position to left of cursor
			} else {
				adjustedLeft = leftPosition;
			}

			tooltip.style.left = `${Math.max(10, adjustedLeft)}px`;
			tooltip.style.top = `${Math.max(10, y - 40)}px`; // position above cursor

			// update tooltip content
			updateTooltipContent(data, metricKey);
		});
	}

	function hideTooltip(index, metricKey) {
		if (tooltipTimeout) clearTimeout(tooltipTimeout);
		tooltipTimeout = setTimeout(() => {
			if (tooltip) {
				tooltip.style.display = 'none';
			}
		}, 150);
	}

	function updateTooltipContent(data, hoveredMetric) {
		if (!tooltip) return;

		try {
			const formattedDate =
				data.date instanceof Date
					? `${data.date.getFullYear()}/${String(data.date.getMonth() + 1).padStart(2, '0')}`
					: 'Unknown Date';

			const visibleMetricsList = metrics.filter((metric) => visibleMetrics[metric.key]);
			const hoveredMetricInfo = metrics.find((metric) => metric.key === hoveredMetric);

			// clear tooltip and build content safely using DOM methods
			tooltip.innerHTML = '';

			// create main container
			const container = document.createElement('div');
			container.className = 'overflow-hidden';

			// create header with colored border
			const header = document.createElement('div');
			header.className = 'border-t-4';
			header.style.borderTopColor = hoveredMetricInfo?.color || '#3b82f6';

			const headerContent = document.createElement('div');
			headerContent.className = 'px-4 py-3 text-gray-800 dark:text-gray-200';

			const headerFlex = document.createElement('div');
			headerFlex.className = 'flex items-center space-x-2';

			// no indicator dot needed for cleaner look

			const textContainer = document.createElement('div');
			textContainer.className = 'flex-1 min-w-0';

			const title = document.createElement('h3');
			title.className = 'text-sm font-bold truncate';
			title.textContent = data.name;

			const date = document.createElement('p');
			date.className = 'text-xs text-gray-600 dark:text-gray-400';
			date.textContent = formattedDate;

			textContainer.appendChild(title);
			textContainer.appendChild(date);
			headerFlex.appendChild(textContainer);
			headerContent.appendChild(headerFlex);
			header.appendChild(headerContent);
			container.appendChild(header);

			// create body content
			const body = document.createElement('div');
			body.className = 'px-4 py-3 space-y-3';

			// recipients section
			const recipientsSection = document.createElement('div');
			recipientsSection.className = 'flex items-center space-x-2';

			// no icon needed for cleaner look

			const recipientsText = document.createElement('span');
			recipientsText.className = 'text-sm text-gray-700 dark:text-gray-300';
			recipientsText.textContent = `Total Recipients: ${data.totalRecipients || 0}`;

			recipientsSection.appendChild(recipientsText);
			body.appendChild(recipientsSection);

			// metrics section
			if (visibleMetricsList.length > 0) {
				const metricsSection = document.createElement('div');
				metricsSection.className =
					'mt-3 pt-3 border-t border-gray-200 dark:border-gray-600 space-y-2';

				visibleMetricsList.forEach((metric) => {
					const metricRow = document.createElement('div');
					metricRow.className = 'flex items-center justify-between';

					const metricLeft = document.createElement('div');
					metricLeft.className = 'flex items-center space-x-2';

					const metricDot = document.createElement('div');
					metricDot.className = 'w-3 h-3 rounded-full';
					metricDot.style.backgroundColor = metric.color;

					const metricLabel = document.createElement('span');
					metricLabel.className = 'text-sm text-gray-700 dark:text-gray-300 flex-1 pr-4';
					metricLabel.textContent = metric.label;

					const metricValue = document.createElement('span');
					metricValue.className = 'text-sm font-semibold ml-auto';
					metricValue.style.color = metric.color;
					metricValue.textContent = Math.round(data[metric.key] || 0) + '%';

					metricLeft.appendChild(metricDot);
					metricLeft.appendChild(metricLabel);
					metricRow.appendChild(metricLeft);
					metricRow.appendChild(metricValue);
					metricsSection.appendChild(metricRow);
				});

				body.appendChild(metricsSection);
			}

			// add click hint if campaign has an id
			if (data.campaignId) {
				const clickHint = document.createElement('div');
				clickHint.className = 'mt-3 pt-3 border-t border-gray-200 dark:border-gray-600';

				const hintText = document.createElement('p');
				hintText.className = 'text-xs text-gray-500 dark:text-gray-400 text-center italic';
				hintText.textContent = 'Click to view campaign details';

				clickHint.appendChild(hintText);
				body.appendChild(clickHint);
			}

			container.appendChild(body);
			tooltip.appendChild(container);
		} catch (e) {
			console.error('Error updating tooltip content:', e);
			hideTooltip();
		}
	}

	function createTooltip(svg, points) {
		points.forEach((point) => {
			point.addEventListener('mouseenter', (e) => {
				const index = parseInt(e.target.getAttribute('data-index'));
				const metricKey = e.target.getAttribute('data-metric');
				const data = chartData[index];
				showTooltip(e, data, index, metricKey);
			});

			point.addEventListener('mouseleave', (e) => {
				const index = parseInt(e.target.getAttribute('data-index'));
				const metricKey = e.target.getAttribute('data-metric');
				hideTooltip(index, metricKey);
			});
		});
	}

	let themeObserver;

	onMount(async () => {
		await tick(); // Wait for DOM/layout

		// Initialize theme detection
		checkTheme();

		// Watch for theme changes
		themeObserver = new MutationObserver(checkTheme);
		themeObserver.observe(document.documentElement, {
			attributes: true,
			attributeFilter: ['class']
		});

		if (sizingContainer) {
			const containerWidth = sizingContainer.parentElement?.clientWidth || 0;
			width = Math.min(Math.max(containerWidth, 300), containerWidth); // Minimum 300px but never exceed container
			if (width > 0) containerReady = true;
			resizeObserver = new ResizeObserver((entries) => {
				for (const entry of entries) {
					const newWidth = entry.contentRect.width;
					if (newWidth > 0) {
						width = Math.min(Math.max(newWidth, 300), newWidth); // Minimum 300px but never exceed container
						containerReady = true;
					}
				}
			});
			resizeObserver.observe(sizingContainer.parentElement || sizingContainer);
		}
	});

	onDestroy(() => {
		if (resizeObserver && sizingContainer) {
			resizeObserver.unobserve(sizingContainer.parentElement || sizingContainer);
		}
		// Clean up theme observer
		if (themeObserver) {
			themeObserver.disconnect();
		}
		if (tooltipTimeout) {
			clearTimeout(tooltipTimeout);
		}
	});

	// merge the known metrics into visibleMetrics but preserve user choices. both
	// chart modes are merged at once so switching mode keeps the toggles of the
	// mode that is not shown. runs once, before the settings are saved
	$effect.pre(() => {
		untrack(() => {
			if (allMetrics.length > 0) {
				const merged = { ...visibleMetrics };
				// add any newly introduced metrics (default visible)
				for (const metric of allMetrics) {
					if (!(metric.key in merged)) {
						merged[metric.key] = true;
					}
					// ensure moving-average keys exist for relevant metrics (keep existing default)
					const mavgKey = `mavg-${metric.key}`;
					if (!(mavgKey in merged)) {
						merged[mavgKey] = merged[mavgKey] ?? false;
					}
				}
				// remove keys that no longer correspond to a known metric
				for (const key of Object.keys(merged)) {
					if (key.startsWith('mavg-')) {
						const base = key.slice(5);
						if (!allMetrics.find((m) => m.key === base)) {
							delete merged[key];
						}
					} else {
						if (!allMetrics.find((m) => m.key === key)) {
							delete merged[key];
						}
					}
				}
				visibleMetrics = merged;
			}
		});
	});

	// the training mode is only offered when there are training campaigns
	$effect.pre(() => {
		if (!hasTraining && chartMode !== 'phishing') {
			chartMode = 'phishing';
		}
	});

	// Auto-adjust trendN and movingAvgN based on available data
	$effect.pre(() => {
		if (chartData.length > 0) {
			// Set trendN to default to the number of campaigns for overall average only if user hasn't set it
			if (!userHasSetTrendN) {
				trendN = chartData.length;
			}

			if (!userHasSetMovingAvgN) {
				if (chartData.length > DENSITY_THRESHOLD) {
					// dense data smooths with a window that grows with the data,
					// clamped so it stays readable at both ends
					movingAvgN = Math.max(5, Math.min(30, Math.round(chartData.length / 20)));
				} else if (movingAvgN > chartData.length) {
					// window larger than the data, fall back to the data length
					movingAvgN = chartData.length;
				} else if (movingAvgN < 1) {
					movingAvgN = 1;
				}
			}
		}
	});

	// persist the settings whenever they change
	$effect.pre(() => {
		try {
			localStorage.setItem(VISIBLE_METRICS_KEY, JSON.stringify(visibleMetrics));
		} catch (e) {
			// ignore errors
		}
	});

	$effect.pre(() => {
		try {
			localStorage.setItem(TIME_RANGE_KEY, selectedTimeRange);
		} catch (e) {
			// ignore errors
		}
	});

	// save trend n, only once the user picked it, so the automatic value keeps
	// following the number of campaigns shown
	$effect.pre(() => {
		if (userHasSetTrendN) {
			try {
				localStorage.setItem(TREND_N_KEY, trendN.toString());
			} catch (e) {
				// ignore errors
			}
		}
	});

	// save moving avg n, only once the user picked it
	$effect.pre(() => {
		if (userHasSetMovingAvgN) {
			try {
				localStorage.setItem(MOVING_AVG_N_KEY, movingAvgN.toString());
			} catch (e) {
				// ignore errors
			}
		}
	});

	$effect.pre(() => {
		try {
			localStorage.setItem(LOG_SCALE_KEY, useLogScale.toString());
		} catch (e) {
			// ignore errors
		}
	});

	$effect.pre(() => {
		try {
			localStorage.setItem(RELATIVE_METRICS_KEY, useRelativeMetrics.toString());
		} catch (e) {
			// ignore errors
		}
	});

	$effect.pre(() => {
		try {
			localStorage.setItem(CHART_MODE_KEY, chartMode);
		} catch (e) {
			// ignore errors
		}
	});

	// Only create chart when width is set and chartData is ready. The chart is
	// drawn again when one of the values read here changes, createChart reads
	// the rest without tracking them
	$effect(() => {
		const ready =
			containerReady && chartContainer && width > 0 && chartData.length > 1 && movingAvgN;
		// reference toggles so they are tracked
		useLogScale;
		useRelativeMetrics;
		chartMode;
		maOnlyMode;
		showMovingAvg;
		showLegend;
		margin;
		metrics;
		if (ready) {
			untrack(() => createChart());
		}
	});
</script>

<div class="w-full box-border" style="contain: layout style;">
	<!-- Hidden sizing element for ResizeObserver -->
	<div
		bind:this={sizingContainer}
		class="chart-container w-full overflow-x-auto"
		style="height:0;overflow:hidden;visibility:hidden;position:absolute;"
	></div>
	<div class="{card} p-4 sm:p-6">
		{#if isLoading}
			<!-- ghost loader with the height of the chart -->
			<div class="animate-pulse">
				<div class="h-5 w-48 bg-gray-200 dark:bg-gray-700 rounded mb-6"></div>
				<div class="h-[240px] w-full rounded-md bg-gray-50 dark:bg-gray-800/50"></div>
			</div>
		{:else if chartData.length < 2}
			<!-- the chart needs two completed campaigns in the time range and mode shown -->
			<div class="flex flex-wrap items-center justify-between gap-2">
				<p class="text-sm text-gray-600 dark:text-gray-400">
					The trend needs at least 2 completed {chartMode === 'training' ? 'training ' : ''}campaigns
					in the time range.
				</p>
				<div class="flex flex-wrap items-center gap-2">
					{#if hasTraining}
						<div
							class="flex items-center rounded overflow-hidden border border-gray-300 dark:border-gray-600 text-xs"
						>
							<button
								type="button"
								class="pc-focus px-2 py-0.5 transition-colors duration-200 {chartMode === 'phishing'
									? 'bg-cta-blue text-white'
									: 'text-gray-700 dark:text-gray-300 hover:bg-gray-100 dark:hover:bg-gray-800'}"
								aria-pressed={chartMode === 'phishing'}
								onclick={() => (chartMode = 'phishing')}>Phishing</button
							>
							<button
								type="button"
								class="pc-focus px-2 py-0.5 transition-colors duration-200 {chartMode === 'training'
									? 'bg-training-completed text-white'
									: 'text-gray-700 dark:text-gray-300 hover:bg-gray-100 dark:hover:bg-gray-800'}"
								aria-pressed={chartMode === 'training'}
								onclick={() => (chartMode = 'training')}>Training</button
							>
						</div>
					{/if}
					<label class="flex items-center gap-1 text-xs text-gray-700 dark:text-gray-300">
						Time range:
						<select bind:value={selectedTimeRange} class="pc-select pc-focus h-6 py-0">
							{#each timeRanges as range}
								<option value={range.value}>{range.label}</option>
							{/each}
						</select>
					</label>
				</div>
			</div>
		{:else}
			<div class="flex flex-row items-center justify-between mb-4 flex-wrap gap-2">
				<h4 class="text-sm font-medium text-gray-600 dark:text-gray-300 m-0">
					Last {trendStats ? trendStats.n : chartData.length} completed {chartMode === 'training'
						? 'training '
						: ''}campaigns
				</h4>
				<div class="flex flex-wrap items-center gap-2">
					{#if hasTraining}
						<div
							class="flex items-center rounded overflow-hidden border border-gray-300 dark:border-gray-600 text-xs"
						>
							<button
								type="button"
								class="pc-focus px-2 py-0.5 transition-colors duration-200 {chartMode === 'phishing'
									? 'bg-cta-blue text-white'
									: 'text-gray-700 dark:text-gray-300 hover:bg-gray-100 dark:hover:bg-gray-800'}"
								aria-pressed={chartMode === 'phishing'}
								onclick={() => (chartMode = 'phishing')}>Phishing</button
							>
							<button
								type="button"
								class="pc-focus px-2 py-0.5 transition-colors duration-200 {chartMode === 'training'
									? 'bg-training-completed text-white'
									: 'text-gray-700 dark:text-gray-300 hover:bg-gray-100 dark:hover:bg-gray-800'}"
								aria-pressed={chartMode === 'training'}
								onclick={() => (chartMode = 'training')}>Training</button
							>
						</div>
					{/if}
					<label class="flex items-center gap-1 text-xs text-gray-700 dark:text-gray-300">
						Time range:
						<select bind:value={selectedTimeRange} class="pc-select pc-focus h-6 py-0">
							{#each timeRanges as range}
								<option value={range.value}>{range.label}</option>
							{/each}
						</select>
					</label>
					<button
						type="button"
						class="pc-focus inline-flex items-center gap-1 rounded px-1 text-xs text-gray-700 dark:text-gray-300 hover:text-cta-blue dark:hover:text-highlight-blue"
						aria-expanded={showOptions}
						aria-controls="campaign-trend-options"
						onclick={() => (showOptions = !showOptions)}
					>
						Chart options
						<svg
							class="h-3 w-3 transition-transform duration-200"
							class:rotate-180={showOptions}
							fill="none"
							viewBox="0 0 24 24"
							stroke="currentColor"
							stroke-width="2"
							aria-hidden="true"><path stroke-linecap="round" stroke-linejoin="round" d="M19 9l-7 7-7-7" /></svg
						>
					</button>
				</div>
			</div>
			{#if showOptions}
				<div
					id="campaign-trend-options"
					class="flex flex-wrap items-center justify-end gap-x-4 gap-y-2 mb-4 text-xs text-gray-700 dark:text-gray-300"
				>
					<label class="flex items-center gap-1">
						Average of the last
						<input
							type="number"
							min="1"
							max={chartData.length}
							bind:value={trendN}
							oninput={() => (userHasSetTrendN = true)}
							class="pc-focus h-6 w-12 px-1 text-center border border-gray-300 dark:border-gray-600 rounded py-0 text-xs bg-white dark:bg-gray-900 text-gray-700 dark:text-gray-200"
						/>
						campaigns
					</label>
					<label class="flex items-center gap-1">
						<input
							type="checkbox"
							checked={showMovingAvg}
							onchange={(e) => setShowMovingAvg(e.currentTarget.checked)}
							class="pc-checkbox pc-focus"
						/>
						Moving average of
						<input
							type="number"
							min="2"
							max={chartData.length}
							bind:value={movingAvgN}
							oninput={() => (userHasSetMovingAvgN = true)}
							disabled={!showMovingAvg && !maOnlyMode}
							class="pc-focus h-6 w-12 px-1 text-center border border-gray-300 dark:border-gray-600 rounded py-0 text-xs bg-white dark:bg-gray-900 text-gray-700 dark:text-gray-200 disabled:opacity-50"
						/>
						campaigns
					</label>
					<label class="flex items-center gap-1">
						<input type="checkbox" bind:checked={useLogScale} class="pc-checkbox pc-focus" />
						Log scale
					</label>
					{#if densePossible}
						<label class="flex items-center gap-1">
							<input type="checkbox" bind:checked={showRawOverride} class="pc-checkbox pc-focus" />
							Show each campaign
						</label>
					{/if}
					<label
						class="flex items-center gap-1"
						title="Each rate is taken of the step before it, so clicks of reads and submissions of clicks"
					>
						<input type="checkbox" bind:checked={useRelativeMetrics} class="pc-checkbox pc-focus" />
						Rate of previous step
					</label>
				</div>
			{/if}
			<!-- the average rates of the campaigns in the trend. They name the lines
			     and a click turns a line on or off, as the legend did -->
			{#if trendStats}
				<!-- one column per rate, so two or three rates spread the full width -->
				<div
					class="grid grid-cols-2 gap-x-4 gap-y-4 mb-6 {{ 2: 'sm:grid-cols-2', 3: 'sm:grid-cols-3' }[
						metrics.length
					] ?? 'sm:grid-cols-4'}"
					data-trend-rates
				>
					{#each metrics as metric (metric.key)}
						{@const isOn = !!visibleMetrics[metric.key]}
						<button
							type="button"
							class="pc-focus min-w-0 rounded-sm text-center transition-opacity duration-200"
							class:opacity-50={!isOn}
							aria-pressed={isOn}
							title={isOn ? `Hide ${metric.label}` : `Show ${metric.label}`}
							onclick={() => toggleMetric(metric.key)}
						>
							<span class="flex items-center justify-center gap-2 text-sm text-gray-600 dark:text-gray-300">
								<span
									class="h-2.5 w-2.5 shrink-0 rounded-full"
									style="background-color: {metric.color}"
									aria-hidden="true"
								></span>
								{metric.label}
							</span>
							<span class="mt-1 block text-2xl font-bold tabular-nums" style="color: {metric.color}">
								{typeof trendStats[metric.key] === 'number' && !isNaN(trendStats[metric.key])
									? `${trendStats[metric.key].toFixed(1)}%`
									: '-'}
							</span>
						</button>
					{/each}
				</div>
			{/if}
			{#key chartKey}
				{#if containerReady}
					<div class="relative">
						<div
							bind:this={chartContainer}
							class="min-h-[220px] w-full box-border relative rounded-md m-1"
							style="contain: layout style; max-height: {compactLegend ? 'none' : '280px'};"
						></div>
						<div
							bind:this={tooltip}
							class="absolute z-50 hidden bg-white dark:bg-gray-900 rounded-lg shadow-xl border border-gray-200 dark:border-gray-700/60 max-w-xs transition-colors duration-200"
						></div>
					</div>
				{/if}
			{/key}
		{/if}
	</div>
</div>

<style>
	:global(.chart-point) {
		transition:
			r 0.3s cubic-bezier(0.4, 0, 0.2, 1),
			stroke-width 0.3s cubic-bezier(0.4, 0, 0.2, 1),
			filter 0.3s cubic-bezier(0.4, 0, 0.2, 1);
	}
	:global(.chart-point:hover) {
		r: 7;
		stroke-width: 4;
		filter: drop-shadow(0 4px 8px rgba(0, 0, 0, 0.25)) !important;
	}
	:global(.chart-point-glow) {
		transition:
			r 0.3s cubic-bezier(0.4, 0, 0.2, 1),
			opacity 0.3s cubic-bezier(0.4, 0, 0.2, 1);
	}

	:global(.legend-item) {
		transition: all 0.2s ease;
	}
	:global(.legend-item:hover) {
		opacity: 0.8 !important;
	}
	:global(.value-label) {
		pointer-events: none;
		transition: opacity 0.3s ease;
	}
	:global(.campaign-trend-chart) {
		width: 100% !important;
		height: auto !important;
		max-width: 100% !important;
		overflow: hidden !important;
		box-sizing: border-box !important;
		display: block !important;
		contain: layout style !important;
		background: transparent;
	}
	:global(.line-enhanced) {
		stroke-width: 5 !important;
		opacity: 1 !important;
		filter: drop-shadow(0 0 4px #0006);
	}
	:global(.line-faded) {
		opacity: 0.2 !important;
	}
</style>
