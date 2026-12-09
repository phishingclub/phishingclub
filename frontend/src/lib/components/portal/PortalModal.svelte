<script module>
	let modalCounter = 0;
</script>

<script>
	// The modal of the portal: the admin Modal look with the title bar in the
	// portal accent, a focus trap, Escape to close and focus given back on close.
	// No help links, so no admin guide URL is in the portal bundle.
	import { fade } from 'svelte/transition';
	import { onMount, tick, untrack } from 'svelte';
	import { beforeNavigate } from '$app/navigation';
	import { scrollBarClassesVertical } from '$lib/utils/scrollbar';

	let {
		headerText = '',
		visible = $bindable(),
		onClose = () => {},
		// '' sizes to the content, 'md' 42rem, 'lg' 48rem, 'xl' 64rem
		width = '',
		// fills the whole window, like the admin Modal fullscreen
		fullscreen = false,
		children
	} = $props();
	if (visible === undefined) visible = false;

	const widthClasses = {
		md: 'sm:max-w-2xl',
		lg: 'sm:max-w-3xl',
		xl: 'sm:max-w-5xl'
	};

	const modalID = `portal-modal-${++modalCounter}`;
	let modalElement = $state.raw();
	let previousActiveElement;
	let isOpen = false;

	const focusable = () => {
		if (!modalElement) return [];
		const selector =
			'button:not([disabled]), [href], input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])';
		return Array.from(modalElement.querySelectorAll(selector)).filter(
			(el) => el.offsetWidth > 0 || el.offsetHeight > 0
		);
	};

	const keyHandler = (e) => {
		if (e.key === 'Escape') {
			close();
			return;
		}
		if (e.key !== 'Tab') return;
		const list = focusable();
		if (list.length === 0) {
			e.preventDefault();
			modalElement?.focus();
			return;
		}
		const first = list[0];
		const last = list[list.length - 1];
		const active = document.activeElement;
		if (e.shiftKey && (active === first || active === modalElement || !modalElement.contains(active))) {
			e.preventDefault();
			last.focus();
		} else if (!e.shiftKey && (active === last || !modalElement.contains(active))) {
			e.preventDefault();
			first.focus();
		}
	};

	const opened = async () => {
		previousActiveElement = document.activeElement;
		window.addEventListener('keydown', keyHandler);
		document.body.style.overflow = 'hidden';
		await tick();
		modalElement?.focus();
	};

	const closed = () => {
		window.removeEventListener('keydown', keyHandler);
		document.body.style.overflow = '';
		if (previousActiveElement && typeof previousActiveElement.focus === 'function') {
			previousActiveElement.focus();
		}
	};

	$effect.pre(() => {
		if (visible && !isOpen) {
			isOpen = true;
			untrack(opened);
		} else if (!visible && isOpen) {
			isOpen = false;
			untrack(closed);
		}
	});

	const close = () => {
		visible = false;
		onClose();
	};

	onMount(() => () => {
		window.removeEventListener('keydown', keyHandler);
		document.body.style.overflow = '';
	});

	// the browser back button closes an open modal on the same page
	beforeNavigate((opts) => {
		if (!opts.from || !opts.to || !visible) return;
		if (opts.type === 'popstate' && opts.from.url.pathname === opts.to.url.pathname) {
			close();
		}
	});
</script>

{#if visible}
	<div>
		<div transition:fade={{ duration: 150 }} class="fixed top-0 left-0 w-full h-full z-40 bg-overlay/[0.92]"></div>
		<div
			class="fixed top-0 left-0 w-full h-full flex justify-center items-center z-50 p-2 sm:p-4 lg:p-6"
			role="dialog"
			aria-modal="true"
			aria-labelledby="{modalID}-title"
		>
			<section
				bind:this={modalElement}
				tabindex="-1"
				class="focus:outline-none ring-1 ring-white/10 bg-white dark:bg-gray-800 flex flex-col shadow-2xl {fullscreen
					? 'fixed inset-0 w-full h-full max-w-none max-h-none rounded-none'
					: widthClasses[width]
						? `rounded-md max-h-full min-w-0 max-w-full w-full ${widthClasses[width]}`
						: 'rounded-md max-h-full min-w-0 max-w-full w-full sm:w-auto sm:min-w-[24rem] xl:max-w-[80rem]'}"
			>
				<div
					class="py-3 pl-4 pr-2 sm:py-4 sm:pl-8 sm:pr-4 flex items-start justify-between gap-3 flex-shrink-0 {fullscreen ? '' : 'rounded-t-md'}"
					style="background: var(--portal-accent); color: var(--portal-on-accent);"
				>
					<h2
						id="{modalID}-title"
						class="flex-1 min-w-0 self-center uppercase font-semibold text-xl sm:text-2xl break-words"
					>
						{headerText}
					</h2>
					<button
						type="button"
						class="inline-flex items-center justify-center w-10 h-10 flex-shrink-0 rounded-md hover:bg-black/10 focus:outline-none focus-visible:ring-2 focus-visible:ring-current"
						onclick={close}
						aria-label="Close"
					>
						<svg class="w-4 h-4" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">
							<path stroke-linecap="round" d="M3 3l10 10M13 3L3 13" />
						</svg>
					</button>
				</div>
				<div
					class="px-4 sm:px-8 overflow-y-auto overflow-x-auto min-h-0 select-text {scrollBarClassesVertical} {fullscreen
						? 'flex-1 flex flex-col'
						: ''}"
				>
					{@render children?.()}
				</div>
			</section>
		</div>
	</div>
{/if}
