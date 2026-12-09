<script>
	// A branding image in a bounded box with its display settings, props only.
	import { imageStyle, boxStyle } from '$lib/portal/branding.js';

	let { src, alt = '', display = {}, boxClass = '' } = $props();
</script>

<div class="flex {boxClass}" style={boxStyle(display)}>
	<img {src} {alt} draggable="false" style={imageStyle(display)} />
</div>
