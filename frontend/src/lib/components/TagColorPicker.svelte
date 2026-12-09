<script>
	import { onDestroy, onMount, tick } from 'svelte';
	import { TAG_COLORS, isHex } from '$lib/utils/tagColor.js';

	// the color popover of a tag: no color, the named colors and a custom one.
	// It sits under anchor, the chip it was opened from, and is fixed to the
	// screen so a scrolling modal does not cut it off. It calls onpick with the
	// chosen color ('' for none) and onclose when it should go away.
	let {
		anchor,
		// the color the tag has now: a named color, a #rrggbb or ''
		value = '',
		// the tag name, for the labels
		tag = '',
		onpick = undefined,
		onclose = undefined
	} = $props();

	let panel;
	let style = $state('visibility: hidden;');

	// the custom color as hue 0..359, saturation and brightness 0..100
	// svelte-ignore state_referenced_locally
	let showCustom = $state(isHex(value));
	let hue = $state(260);
	let sat = $state(70);
	let val = $state(80);
	let hex = $state('');
	let svEl = $state.raw();
	let dragging = false;

	const hsvToHex = (h, s, v) => {
		s /= 100;
		v /= 100;
		const c = v * s;
		const x = c * (1 - Math.abs(((h / 60) % 2) - 1));
		const m = v - c;
		let rgb;
		if (h < 60) rgb = [c, x, 0];
		else if (h < 120) rgb = [x, c, 0];
		else if (h < 180) rgb = [0, c, x];
		else if (h < 240) rgb = [0, x, c];
		else if (h < 300) rgb = [x, 0, c];
		else rgb = [c, 0, x];
		return (
			'#' +
			rgb
				.map((n) =>
					Math.round((n + m) * 255)
						.toString(16)
						.padStart(2, '0')
				)
				.join('')
		);
	};
	const hexToHsv = (text) => {
		const m = /^#?([0-9a-f]{2})([0-9a-f]{2})([0-9a-f]{2})$/i.exec(text || '');
		if (!m) return null;
		const r = parseInt(m[1], 16) / 255;
		const g = parseInt(m[2], 16) / 255;
		const b = parseInt(m[3], 16) / 255;
		const mx = Math.max(r, g, b);
		const d = mx - Math.min(r, g, b);
		let h = 0;
		if (d) {
			if (mx === r) h = ((g - b) / d) % 6;
			else if (mx === g) h = (b - r) / d + 2;
			else h = (r - g) / d + 4;
			h *= 60;
			if (h < 0) h += 360;
		}
		return {
			h: Math.min(359, Math.round(h)),
			s: Math.round(mx === 0 ? 0 : (d / mx) * 100),
			v: Math.round(mx * 100)
		};
	};

	const seed = () => {
		const hsv = hexToHsv(isHex(value) ? value : '');
		if (hsv) {
			hue = hsv.h;
			sat = hsv.s;
			val = hsv.v;
		}
		hex = hsv ? value : hsvToHex(hue, sat, val);
	};
	seed();

	const position = () => {
		if (!anchor || !panel) return;
		const r = anchor.getBoundingClientRect();
		const gap = 6;
		const vw = document.documentElement.clientWidth;
		const vh = window.innerHeight;
		const w = panel.offsetWidth;
		const h = panel.offsetHeight;
		const left = Math.max(8, Math.min(r.left, vw - w - 8));
		let top = r.bottom + gap;
		if (top + h > vh - 8) {
			top = Math.max(8, r.top - h - gap);
		}
		style = `left: ${left}px; top: ${top}px;`;
	};

	onMount(async () => {
		await tick();
		position();
		// the panel is hidden until it has a position and a hidden element takes
		// no focus, so the focus waits for the position to show
		await tick();
		(panel?.querySelector('[aria-pressed="true"]') || panel?.querySelector('button'))?.focus({
			preventScroll: true
		});
	});

	// a color set with the keys is stored when the keys rest, not per key press
	let keyTimer;
	const pickSoon = (color) => {
		clearTimeout(keyTimer);
		keyTimer = setTimeout(() => pick(color), 400);
	};
	onDestroy(() => clearTimeout(keyTimer));

	const close = () => onclose?.();
	const pick = (color) => onpick?.(color);

	// a named color or no color is one click, so the popover closes with it
	const pickNamed = (color) => {
		pick(color);
		close();
	};

	const toggleCustom = async () => {
		showCustom = !showCustom;
		await tick();
		position();
	};

	// the square sets saturation left to right and brightness bottom to top
	const svFromEvent = (e) => {
		const r = svEl.getBoundingClientRect();
		const x = Math.max(0, Math.min(1, (e.clientX - r.left) / r.width));
		const y = Math.max(0, Math.min(1, (e.clientY - r.top) / r.height));
		sat = Math.round(x * 100);
		val = Math.round((1 - y) * 100);
		hex = hsvToHex(hue, sat, val);
	};
	const svDown = (e) => {
		dragging = true;
		svEl.setPointerCapture(e.pointerId);
		svFromEvent(e);
	};
	const svMove = (e) => {
		if (dragging) svFromEvent(e);
	};
	// the color is stored when the drag ends, not on every move
	const svUp = (e) => {
		if (!dragging) return;
		dragging = false;
		try {
			svEl.releasePointerCapture(e.pointerId);
		} catch (_) {
			// the pointer was already released
		}
		pick(hex);
	};
	// the arrow keys move the square by one step
	const svKey = (e) => {
		const step = { ArrowLeft: [-2, 0], ArrowRight: [2, 0], ArrowUp: [0, 2], ArrowDown: [0, -2] }[
			e.key
		];
		if (!step) return;
		e.preventDefault();
		sat = Math.max(0, Math.min(100, sat + step[0]));
		val = Math.max(0, Math.min(100, val + step[1]));
		hex = hsvToHex(hue, sat, val);
		pickSoon(hex);
	};
	const onHue = () => {
		hex = hsvToHex(hue, sat, val);
	};
	const onHexInput = (e) => {
		hex = e.target.value.trim().toLowerCase();
		if (!isHex(hex)) return;
		const hsv = hexToHsv(hex);
		hue = hsv.h;
		sat = hsv.s;
		val = hsv.v;
		pick(hex);
	};

	const onWindowKey = (e) => {
		if (e.key === 'Escape') {
			// the popover closes alone, the modal under it stays open
			e.preventDefault();
			e.stopPropagation();
			close();
		}
	};
	const onWindowDown = (e) => {
		if (panel?.contains(e.target) || anchor?.contains(e.target)) return;
		close();
	};
	const onWindowScroll = (e) => {
		if (panel?.contains(e.target)) return;
		close();
	};

	const swatch =
		'flex h-6 w-6 items-center justify-center rounded-full border transition-colors duration-200 focus:outline-none focus-visible:ring-2 focus-visible:ring-cta-blue dark:focus-visible:ring-highlight-blue';
	const swatchOn =
		'border-cta-blue ring-2 ring-cta-blue/30 dark:border-highlight-blue dark:ring-highlight-blue/30';
	const swatchOff = 'border-transparent hover:border-gray-300 dark:hover:border-gray-500';
</script>

<svelte:window
	onkeydowncapture={onWindowKey}
	onmousedowncapture={onWindowDown}
	onscrollcapture={onWindowScroll}
	onresize={close}
/>

<div
	bind:this={panel}
	role="dialog"
	aria-label={`Color of the tag ${tag}`}
	class="fixed z-[9999] rounded-md border border-gray-200 bg-white p-2 shadow-lg transition-colors duration-200 dark:border-gray-700/60 dark:bg-gray-900"
	{style}
>
	<div class="grid grid-cols-6 gap-1.5">
		<button
			type="button"
			class="{swatch} {value ? swatchOff : swatchOn}"
			title="No color"
			aria-label="No color"
			aria-pressed={!value}
			onclick={() => pickNamed('')}
		>
			<!-- an empty ring with a line through it: no color -->
			<span
				class="relative h-3.5 w-3.5 overflow-hidden rounded-full border border-gray-400 dark:border-gray-500"
			>
				<span
					class="absolute left-1/2 top-1/2 h-px w-5 -translate-x-1/2 -translate-y-1/2 -rotate-45 bg-gray-400 dark:bg-gray-500"
				></span>
			</span>
		</button>
		{#each TAG_COLORS as c}
			<button
				type="button"
				class="{swatch} {value === c.key ? swatchOn : swatchOff}"
				title={c.key}
				aria-label={c.key}
				aria-pressed={value === c.key}
				onclick={() => pickNamed(c.key)}
			>
				<span class="h-3.5 w-3.5 rounded-full {c.dot}"></span>
			</button>
		{/each}
		<button
			type="button"
			class="{swatch} {isHex(value) ? swatchOn : swatchOff}"
			title="Custom color"
			aria-label="Custom color"
			aria-pressed={isHex(value)}
			aria-expanded={showCustom}
			onclick={toggleCustom}
		>
			<span
				class="h-3.5 w-3.5 rounded-full"
				style={isHex(value)
					? `background-color: ${value};`
					: 'background: conic-gradient(from 0deg, #ef4444, #f59e0b, #10b981, #3b82f6, #8b5cf6, #ec4899, #ef4444);'}
			></span>
		</button>
	</div>

	{#if showCustom}
		<div class="mt-2 border-t border-gray-200 pt-2 dark:border-gray-700">
			<div
				bind:this={svEl}
				onpointerdown={svDown}
				onpointermove={svMove}
				onpointerup={svUp}
				onpointercancel={svUp}
				onkeydown={svKey}
				role="slider"
				tabindex="0"
				aria-label="Saturation and brightness"
				aria-valuemin={0}
				aria-valuemax={100}
				aria-valuenow={val}
				aria-valuetext={hex}
				class="relative h-24 w-full cursor-crosshair touch-none rounded focus:outline-none focus-visible:ring-2 focus-visible:ring-cta-blue dark:focus-visible:ring-highlight-blue"
				style="background: linear-gradient(to top, #000, rgba(0,0,0,0)), linear-gradient(to right, #fff, hsl({hue} 100% 50%));"
			>
				<span
					class="pointer-events-none absolute h-3 w-3 -translate-x-1/2 -translate-y-1/2 rounded-full border-2 border-white shadow"
					style="left: {sat}%; top: {100 - val}%; background-color: {isHex(hex)
						? hex
						: 'transparent'};"
				></span>
			</div>
			<input
				type="range"
				min="0"
				max="359"
				bind:value={hue}
				oninput={onHue}
				onchange={() => pickSoon(hex)}
				aria-label="Hue"
				class="hue mt-2 block h-3 w-full cursor-pointer rounded-full focus:outline-none focus-visible:ring-2 focus-visible:ring-cta-blue dark:focus-visible:ring-highlight-blue"
				style="background: linear-gradient(to right, red, yellow, lime, cyan, blue, magenta, red);"
			/>
			<input
				type="text"
				maxlength="7"
				placeholder="#rrggbb"
				value={hex}
				oninput={onHexInput}
				onkeydown={(e) => {
					// Enter here must not send the form the field sits in
					if (e.key === 'Enter') e.preventDefault();
				}}
				autocomplete="off"
				spellcheck="false"
				aria-label="Hex color"
				class="mt-2 w-full rounded-md border border-transparent bg-grayblue-light px-2 py-1 font-mono text-xs text-slate-800 transition-colors duration-200 focus:border-cta-blue focus:outline-none focus:ring-2 focus:ring-cta-blue/30 dark:border-gray-700 dark:bg-gray-900/60 dark:text-gray-300 dark:focus:border-highlight-blue dark:focus:ring-highlight-blue/30"
			/>
		</div>
	{/if}
</div>

<style>
	/* a round white thumb on the hue strip, the same in both browser engines */
	input.hue {
		-webkit-appearance: none;
		appearance: none;
	}
	input.hue::-webkit-slider-thumb {
		-webkit-appearance: none;
		height: 14px;
		width: 14px;
		border-radius: 9999px;
		background: #fff;
		border: 1px solid rgba(0, 0, 0, 0.35);
		box-shadow: 0 0 2px rgba(0, 0, 0, 0.4);
		cursor: pointer;
	}
	input.hue::-moz-range-thumb {
		height: 14px;
		width: 14px;
		border-radius: 9999px;
		background: #fff;
		border: 1px solid rgba(0, 0, 0, 0.35);
		cursor: pointer;
	}
</style>
