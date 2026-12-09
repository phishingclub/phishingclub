<script module>
	let instanceCount = 0;
</script>

<script>
	import FieldLabel from './form/FieldLabel.svelte';
	import { addToast } from '$lib/store/toast';
	import { local_yyyy_mm_dd } from '$lib/utils/api-utils';

	// bind a element to this component input field
	// use like <DateTimeField bind:bindToDate={varYouWantToBindTheInputFieldTo} />
	let {
		bindToDate = $bindable(),
		// use like <DateTimeField bind:bindToTime={varYouWantToBindTheInputFieldTo} />
		bindToTime = $bindable(),
		defaultValue = '', // default checkbox value
		// for binding value, however this will contain the local value
		// for the intial input, the value is expected in a UTC string format, so is converted to
		// a locale string for the input field. The consumer must convert the from local to UTC or etc
		// when using the value, but should not mutate this value.
		value = $bindable(),
		resets = true, // reset value on parent form reset
		onChange = (value) => {},
		toolTipText = '',
		optional = false,
		disabled = false,
		readonly = false,
		required = false,
		min = new Date(),
		// the id of an error or help text read with both inputs
		ariaDescribedBy = null,
		/** @type {'small'|'medium'|'large'} */
		labelWidth = 'large',
		children
	} = $props();
	if (bindToDate === undefined) bindToDate = null;
	if (bindToTime === undefined) bindToTime = null;
	// the field reads defaultValue once, when it is created
	// svelte-ignore state_referenced_locally
	if (value === undefined) value = defaultValue;
	let minDate = $state('');
	const labelId = `datetime-label-${++instanceCount}`;
	const editableClass =
		'bg-grayblue-light dark:bg-gray-900/60 text-slate-800 dark:text-gray-300 border-transparent dark:border-gray-700 focus:border-cta-blue focus:ring-cta-blue/30 dark:focus:border-highlight-blue dark:focus:ring-highlight-blue/30';
	const readonlyClass =
		'cursor-default bg-gray-100 dark:bg-gray-800 text-gray-500 dark:text-gray-400 border-dashed border-gray-300 dark:border-gray-600 focus:ring-gray-300/40 dark:focus:ring-gray-600/40';
	let minTime = $state('');

	// bind to parent form element, if there is one
	let parentForm = null;
	// listen to parent form reset event, if one exists
	let parentFormResetListener = null;
	let dateValue = $state('');
	let timeValue = $state('');

	$effect.pre(() => {
		if (!!value) {
			let x = new Date(value);
			const hours = x.getHours().toString().padStart(2, '0');
			const minutes = x.getMinutes().toString().padStart(2, '0');
			dateValue = local_yyyy_mm_dd(x);
			timeValue = `${hours}:${minutes}`;
			value = x.toString();
		} else {
			value = null;
			dateValue = '';
			timeValue = '';
		}
	});
	$effect.pre(() => {
		if (!!min) {
			minDate = local_yyyy_mm_dd(min);
			const hours = min.getHours().toString().padStart(2, '0');
			const minutes = min.getMinutes().toString().padStart(2, '0');
			minTime = `${hours}:${minutes}`;
			// only keep the minimum time when the selected day is the min day.
			// both are local date strings. parsing a date only string with new Date
			// reads it as UTC and shifts the day for timezones behind UTC.
			if (dateValue && dateValue !== minDate) {
				minTime = '';
			}
		}
	});

	$effect(() => {
		// handle reset
		if (!bindToDate || parentForm || !resets) {
			return;
		}
		const form = bindToDate.closest('form');
		if (!form) {
			return;
		}
		parentForm = form;
		parentFormResetListener = (event) => {
			event.preventDefault();
			dateValue = '';
			timeValue = '';
			value = defaultValue;
		};
		form.addEventListener('reset', parentFormResetListener);
		return () => {
			form.removeEventListener('reset', parentFormResetListener);
			parentForm = null;
		};
	});

	const onChangeDate = () => {
		setValue();
		onChange(value);
	};
	const onChangeTime = () => {
		setValue();
		onChange(value);
	};
	const setValue = () => {
		if (!dateValue || !timeValue) {
			return;
		}
		value = `${dateValue}T${timeValue}`;
	};
</script>

<div
	class="flex flex-col py-2"
	class:w-20={labelWidth === 'small'}
	class:w-32={labelWidth === 'medium'}
	class:w-60={labelWidth === 'large'}
>
	<FieldLabel id={labelId} {toolTipText} {optional}>{@render children?.()}</FieldLabel>
</div>
<div class="flex flex-row flex-wrap gap-2">
	<span id="{labelId}-date" class="sr-only">date</span>
	<span id="{labelId}-time" class="sr-only">time</span>
	<input
		type="date"
		min={minDate}
		bind:this={bindToDate}
		bind:value={dateValue}
		onchange={onChangeDate}
		onselect={onChangeDate}
		{disabled}
		{readonly}
		{required}
		autocomplete="off"
		aria-labelledby="{labelId} {labelId}-date"
		aria-describedby={ariaDescribedBy}
		class="date-input w-44 rounded-md py-2 px-2 border font-normal transition-colors duration-200 focus:outline-none focus:ring-2 disabled:opacity-60 disabled:cursor-not-allowed {readonly
			? readonlyClass
			: editableClass}"
	/>
	<input
		type="time"
		min={minTime}
		bind:this={bindToTime}
		bind:value={timeValue}
		onselect={onChangeTime}
		onchange={onChangeTime}
		{disabled}
		{readonly}
		{required}
		autocomplete="off"
		aria-labelledby="{labelId} {labelId}-time"
		aria-describedby={ariaDescribedBy}
		class="time-input text-center rounded-md py-2 px-2 border font-normal transition-colors duration-200 focus:outline-none focus:ring-2 disabled:opacity-60 disabled:cursor-not-allowed {readonly
			? readonlyClass
			: editableClass}"
	/>
</div>
