<script>
	import TableDropDownButton from './TableDropDownButton.svelte';

	let { disabled = false, title = '', name = 'View', onclick = undefined } = $props();
	const shownTitle = $derived(disabled && !title ? 'Disabled' : title);
</script>

<TableDropDownButton {name} title={shownTitle} {onclick} {disabled} />
