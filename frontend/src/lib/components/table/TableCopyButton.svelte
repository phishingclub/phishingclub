<script>
	import { untrack } from 'svelte';
	import TableDropDownButton from './TableDropDownButton.svelte';

	let { disabled = false, title = 'Copy', onclick = undefined } = $props();

	untrack(() => {
		if (disabled && !title) {
			title = 'Disabled';
		}
	});
</script>

<TableDropDownButton name={'Copy'} {title} {onclick} {disabled} />
