<script>
	import { onClickCopy } from '$lib/utils/common';

	let { text } = $props();
</script>

<button
	class="hover:bg-gray-100 dark:hover:bg-gray-800/40 px-2 py-1 rounded-md transition-colors w-full text-left text-ellipsis overflow-hidden text-gray-900 dark:text-gray-200"
	title={text}
	onclick={() => onClickCopy(text)}
>
	{text}
</button>
