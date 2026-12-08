<script>
	// A branding image in a bounded box with its display settings, props only.
	import { imageStyle, boxStyle } from '$lib/portal/branding.js';

	export let src;
	export let alt = '';
	export let display = {};
	export let boxClass = '';
</script>

<div class="flex {boxClass}" style={boxStyle(display)}>
	<img {src} {alt} draggable="false" style={imageStyle(display)} />
</div>
