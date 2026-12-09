<script>
	import Tag from './Tag.svelte';

	// Marks a feature that is not final yet (Beta, Experimental). Use onDark on the blue menus.
	let {
		onDark = false,
		label = 'Beta',
		title = `This feature is ${label === 'Beta' ? 'in beta' : label.toLowerCase()}`
	} = $props();
</script>

<Tag {onDark} {title} class="ml-2">{label}</Tag>
