<script module>
	import * as monacoModule from 'monaco-editor';

	// Registered once for the whole app. The providers are global to the html
	// language, so a module level guard keeps a second editor from adding a
	// duplicate. rb is the client that {{RemoteBrowserScript "name"}} injects into
	// a phishing page, so the features are only offered inside a <script> block.
	let rbFeaturesRegistered = false;

	// One source of truth for both completion and hover.
	const RB_OBJECT_DETAIL = 'Remote Browser client (window.rb)';
	const RB_OBJECT_DOC =
		'`rb` (alias `window.rb`). Client injected by `{{RemoteBrowserScript "name"}}`. Connects the phishing page to the remote browser session over WebSocket.\n\nMethods: `on(event, handler)`, `send(event, data)`, `mountStream(name, element)`.';

	const RB_MEMBERS = [
		{
			name: 'on',
			detail: '(event: string, handler: (data) => void): void',
			insertText: "on('${1:event}', function (data) {\n\t$0\n})",
			doc: 'Subscribe to an event the remote browser script sends with `emit()`.\n\nStream form: `rb.on("stream_start", name, handler)` and `rb.on("stream_stop", name, handler)` fire when a named stream starts or stops.'
		},
		{
			name: 'send',
			detail: '(event: string, data?: any): void',
			insertText: "send('${1:event}'${2:, data})",
			doc: 'Send an event and optional data to the running remote browser script. The script receives it through `waitForEvent()` or `s.on()`.'
		},
		{
			name: 'mountStream',
			detail: '(name: string, element: HTMLElement, opts?: object): void',
			insertText: "mountStream('${1:name}', ${2:element})",
			doc: 'Mount a named element stream the script started with `s.stream(selector, name)` into a page element, for example a captcha. Forwards mouse and keyboard input back to the streamed element.'
		}
	];

	// beforeText is the source from the document start up to a point. True when
	// that point sits inside an open <script> block.
	function rbInScript(beforeText) {
		const openIdx = beforeText.lastIndexOf('<script');
		const closeIdx = beforeText.lastIndexOf('</script');
		return openIdx !== -1 && openIdx >= closeIdx;
	}

	function ensureRbLanguageFeatures() {
		if (rbFeaturesRegistered) return;
		rbFeaturesRegistered = true;
		const Kind = monacoModule.languages.CompletionItemKind;
		const AsSnippet = monacoModule.languages.CompletionItemInsertTextRule.InsertAsSnippet;

		monacoModule.languages.registerCompletionItemProvider('html', {
			triggerCharacters: ['.'],
			provideCompletionItems(model, position) {
				const before = model.getValueInRange({
					startLineNumber: 1,
					startColumn: 1,
					endLineNumber: position.lineNumber,
					endColumn: position.column
				});
				if (!rbInScript(before)) {
					return { suggestions: [] };
				}

				const lineBefore = before.slice(before.lastIndexOf('\n') + 1);
				const word = model.getWordUntilPosition(position);
				const range = {
					startLineNumber: position.lineNumber,
					endLineNumber: position.lineNumber,
					startColumn: word.startColumn,
					endColumn: word.endColumn
				};

				// member access on rb / window.rb / remoteBrowser
				if (/(?:^|[^\w$.])(?:window\s*\.\s*)?(?:rb|remoteBrowser)\s*\.\s*[\w$]*$/.test(lineBefore)) {
					return {
						suggestions: RB_MEMBERS.map((m) => ({
							label: m.name,
							kind: Kind.Method,
							insertText: m.insertText,
							insertTextRules: AsSnippet,
							range,
							detail: m.detail,
							documentation: { value: m.doc }
						}))
					};
				}

				// bare identifier: offer the rb object, but not right after another dot
				const uptoWord = lineBefore.slice(0, lineBefore.length - word.word.length);
				if (/\.\s*$/.test(uptoWord)) {
					return { suggestions: [] };
				}
				return {
					suggestions: [
						{
							label: 'rb',
							kind: Kind.Variable,
							insertText: 'rb',
							range,
							detail: RB_OBJECT_DETAIL,
							documentation: { value: RB_OBJECT_DOC }
						}
					]
				};
			}
		});

		monacoModule.languages.registerHoverProvider('html', {
			provideHover(model, position) {
				const before = model.getValueInRange({
					startLineNumber: 1,
					startColumn: 1,
					endLineNumber: position.lineNumber,
					endColumn: position.column
				});
				if (!rbInScript(before)) return null;

				const w = model.getWordAtPosition(position);
				if (!w) return null;
				const lineContent = model.getLineContent(position.lineNumber);
				const beforeWord = lineContent.slice(0, w.startColumn - 1);
				const range = new monacoModule.Range(
					position.lineNumber,
					w.startColumn,
					position.lineNumber,
					w.endColumn
				);

				// rb / window.rb / remoteBrowser object itself
				if (w.word === 'rb' || w.word === 'remoteBrowser') {
					const endsWithDot = /\.\s*$/.test(beforeWord);
					const isWindowRb = /(?:^|[^\w$])window\s*\.\s*$/.test(beforeWord);
					if (endsWithDot && !isWindowRb) return null;
					return { range, contents: [{ value: RB_OBJECT_DOC }] };
				}

				// a member accessed on rb
				const m = RB_MEMBERS.find((x) => x.name === w.word);
				if (
					m &&
					/(?:^|[^\w$.])(?:window\s*\.\s*)?(?:rb|remoteBrowser)\s*\.\s*$/.test(beforeWord)
				) {
					return {
						range,
						contents: [{ value: '```js\nrb.' + w.word + m.detail + '\n```' }, { value: m.doc }]
					};
				}
				return null;
			}
		});
	}
</script>

<script>
	import { onMount, tick } from 'svelte';
	import * as monaco from 'monaco-editor';
	import { pcDarkTheme } from './monacoTheme.js';
	import editorWorker from 'monaco-editor/esm/vs/editor/editor.worker?worker';
	import htmlWorker from 'monaco-editor/esm/vs/language/html/html.worker?worker';
	import * as vimModule from 'monaco-vim';
	import { BiMap } from '$lib/utils/maps';
	import { previewQR as generateQR } from '$lib/utils/qrPreview';
	import { submitPreviewForm } from '$lib/utils/safePreview.js';
	import { replaceHostUpper } from '$lib/utils/hostUpper.js';
	import { vimModeEnabled } from '$lib/store/vimMode.js';
	import {
		setupVimClipboardIntegration,
		destroyVimClipboardIntegration
	} from '$lib/utils/vimClipboard.js';
	import { displayMode, showsRedTeam } from '$lib/store/displayMode';

	let {
		/** @type {'domain'|'page'|'email'|'report'} */
		contentType,
		value = $bindable(),
		baseURL = 'example.test',
		domainMap = new BiMap({}),
		selectedDomain = $bindable(),
		externalVimMode = null, // allow external control of vim mode
		attachments = [], // array of email attachments for inline image preview
		// for a report, the sample data the preview renders and the variables the
		// insert menu offers, the campaign report ones when not set. Read on mount
		reportSample = null,
		reportVariables = null,
		// for a campaign report, true previews with the training sample data
		reportTraining = false,
		// height of the editor and preview area when not expanded, any CSS length
		height = 'max(16rem, min(55vh, calc(100dvh - 20rem)))',
		children
	} = $props();
	if (selectedDomain === undefined) selectedDomain = '';
	let localVimMode = $derived(externalVimMode !== null ? externalVimMode : $vimModeEnabled);
	let editor = $state.raw(null);
	let previewFrame = null;
	// the next preview loads into a hidden frame and replaces the shown one once
	// it is ready, so an edit does not flash the preview back to the top
	let pendingPreviewFrame = null;
	let pendingPreviewTimeoutID = null;
	// the scroll position of the shown preview, handed to the next one
	let previewScroll = { x: 0, y: 0 };
	// unique names so the preview form can target this editor's iframes
	let previewFrameName = 'pc-preview-' + Math.random().toString(36).slice(2);
	let previewFrameCount = 0;
	let previewRenderDelayID = null;
	let previewRenderDelay = 250;
	let isRenderingPreview = false;
	let previousQRCode = '';
	let previousQRHash = 0;

	let isPreviewVisible = $state(false);
	let fileInputRef = $state();
	let shadowContainer = $state(null);
	let vimStatusBar = $state(null);
	let isDestroyed = $state(false);
	let editorContainer = $state(null);
	let isExpanded = $state(false);

	// reports are printed by Chromium on A4 portrait with no margins, laid out
	// at 794px wide (210mm at 96 dpi). the report preview lays the document out
	// at that width and scales it to fit the pane, so lines wrap like in the PDF.
	// page breaks are not drawn because only Chromium knows where they fall.
	const A4_WIDTH_PX = 794;
	let isA4Preview = $derived(contentType === 'report');
	let pageViewWidth = $state(0);
	let pageViewHeight = $state(0);
	let pageGap = $derived(pageViewWidth < 480 ? 8 : 16);
	let pageScale = $derived(
		pageViewWidth > 0
			? Math.min(1.5, Math.max(0.1, (pageViewWidth - pageGap * 2) / A4_WIDTH_PX))
			: 1
	);
	let pageShownWidth = $derived(A4_WIDTH_PX * pageScale);
	let pageShownHeight = $derived(Math.max(0, pageViewHeight - pageGap * 2));

	const apiTemplates = [
		{ label: 'Custom Field 1', text: '{{.CustomField1}}' },
		{ label: 'Custom Field 2', text: '{{.CustomField2}}' },
		{ label: 'Custom Field 3', text: '{{.CustomField3}}' },
		{ label: 'Custom Field 4', text: '{{.CustomField4}}' }
	];
	const emailTemplates = [
		{ label: 'Tracker', text: '{{.Tracker}}' },
		{ label: 'Tracking URL', text: '{{.TrackingURL}}' }
	];

	const templates = {
		Email: [
			{ label: 'To', text: '{{.To}}' },
			{ label: 'From', text: '{{.From}}' }
		],
		Recipient: [
			{ label: 'FirstName', text: '{{.FirstName}}' },
			{ label: 'LastName', text: '{{.LastName}}' },
			{ label: 'Email', text: '{{.Email}}' },
			{ label: 'Phone', text: '{{.Phone}}' },
			{ label: 'Position', text: '{{.Position}}' },
			{ label: 'Department', text: '{{.Department}}' },
			{ label: 'City', text: '{{.City}}' },
			{ label: 'Country', text: '{{.Country}}' },
			{ label: 'Misc', text: '{{.Misc}}' }
		],
		'URLs & Tracking': [
			{ label: 'Base URL', text: '{{.BaseURL}}' },
			{ label: 'URL', text: '{{.URL}}' },
			{ label: 'Before Landing Page URL', text: '{{.BeforeLandingPageURL}}' },
			{ label: 'Landing Page URL', text: '{{.LandingPageURL}}' },
			{ label: 'After Landing Page URL', text: '{{.AfterLandingPageURL}}' }
		],
		Functions: [
			{ label: 'URL as QR HTML', text: '{{qr .URL 4}}' },
			{ label: 'URL escape', text: '{{urlEscape "content" }}' },
			{ label: 'Random letters', text: '{{randAlpha 8}}' },
			{ label: 'Random number', text: '{{randInt 1 4}}' },
			{ label: 'Date', text: '{{date "Y-m-d H:i:s" 0}}' },
			{ label: 'Date from Unix time', text: '{{dateUnix "Y-m-d H:i:s" 1735722000}}' },
			{ label: 'Base64', text: '{{base64 "text"}}' },
			{ label: 'Add', text: '{{add 1 2}}' },
			{ label: 'Subtract', text: '{{sub 10 4}}' },
			{ label: 'Multiply', text: '{{mul 1.0 1.0}}' },
			{ label: 'Divide (0 when dividing by 0)', text: '{{div 10 4}}' },
			{ label: 'Uppercase host letters', text: '{{.URL | hostUpper "i" 1}}' }
		]
	};

	// device code templates are only available in modes that show red team features
	const deviceCodeTemplates = [
		{ label: 'User Code', text: '{{MicrosoftDeviceCode}}' },
		{ label: 'Verification URL', text: '{{MicrosoftDeviceCodeURL}}' },
		{ label: 'Captured', text: '{{DeviceCodeCaptured}}' }
	];

	let computedTemplates = $derived(
		(() => {
			const result = { ...templates };
			if (showsRedTeam($displayMode) && contentType !== 'report') {
				result['Device Code'] = deviceCodeTemplates;
			}
			if (showsRedTeam($displayMode) && contentType === 'page') {
				result['Remote Browser'] = [
					{ label: 'Script', text: '{{RemoteBrowserScript "remote_browser_name"}}' }
				];
			}
			return result;
		})()
	);

	const reportCategories = {
		// one naming scheme: "(count)" is a number of people, "% of targets" is
		// out of everyone in the campaign, "% of opened" and the like is out of
		// the step before. "rounded" prints a whole number like 27, "one decimal"
		// prints a number like 26.7
		'Campaign Info': [
			{ label: 'Campaign name', text: '{{.CampaignName}}' },
			{ label: 'Company name', text: '{{.CompanyName}}' },
			{ label: 'Report date', text: '{{.ReportDate}}' },
			{ label: 'Delivery start date', text: '{{.CampaignStartDate}}' },
			{ label: 'Delivery end date', text: '{{.CampaignEndDate}}' },
			{ label: 'Closed date', text: '{{.CampaignClosedAt}}' },
			{ label: 'Report date, own format', text: '{{dateUnix "d/m/Y" .ReportUnix}}' },
			{ label: 'Delivery start, own format', text: '{{dateUnix "d/m/Y H:i" .DeliveryStartUnix}}' },
			{ label: 'Delivery end, own format', text: '{{dateUnix "d/m/Y H:i" .DeliveryEndUnix}}' },
			{ label: 'Closed, own format', text: '{{dateUnix "d/m/Y H:i" .ClosedUnix}}' },
			{ label: 'Anonymous campaign (if)', text: '{{if .Anonymous}}\n\n{{end}}' }
		],
		Counts: [
			{ label: 'Targets (count)', text: '{{.TotalTargets}}' },
			{ label: 'Emails sent (count)', text: '{{.EmailsSent}}' },
			{ label: 'Emails opened (count)', text: '{{.EmailsOpened}}' },
			{ label: 'Clicked (count)', text: '{{.ResultClicked}}' },
			{ label: 'Submitted data (count)', text: '{{.ResultSubmitted}}' },
			{ label: 'Reported (count)', text: '{{.ResultReported}}' }
		],
		'% of targets': [
			{ label: 'Sent % of targets, one decimal', text: '{{printf "%.1f" .SentRate}}' },
			{ label: 'Opened % of targets, one decimal', text: '{{printf "%.1f" .OpenRate}}' },
			{ label: 'Clicked % of targets, rounded', text: '{{.ResultClickedPercent}}' },
			{ label: 'Clicked % of targets, one decimal', text: '{{printf "%.1f" .ClickRate}}' },
			{ label: 'Submitted data % of targets, rounded', text: '{{.ResultSubmittedPercent}}' },
			{ label: 'Submitted data % of targets, one decimal', text: '{{printf "%.1f" .SubmitRate}}' },
			{ label: 'Reported % of targets, rounded', text: '{{.ResultReportedPercent}}' },
			{ label: 'Reported % of targets, one decimal', text: '{{printf "%.1f" .ReportRate}}' }
		],
		'% of step before': [
			{ label: 'Opened % of sent, rounded', text: '{{.OpenedOfSent}}' },
			{ label: 'Clicked % of opened, rounded', text: '{{.ClickedOfOpened}}' },
			{ label: 'Submitted data % of clicked, rounded', text: '{{.SubmittedOfClicked}}' }
		],
		'Awareness Training': [
			{ label: 'Training campaign (if)', text: '{{if .IsTraining}}\n\n{{end}}' },
			{ label: 'Training started (count)', text: '{{.TrainingStarted}}' },
			{ label: 'Training started % of targets, rounded', text: '{{.TrainingStartedPercent}}' },
			{ label: 'Training started % of targets, one decimal', text: '{{printf "%.1f" .TrainingStartedRate}}' },
			{ label: 'Training started % of opened, rounded', text: '{{.StartedOfOpened}}' },
			{ label: 'Training completed (count)', text: '{{.TrainingCompleted}}' },
			{ label: 'Training completed % of targets, rounded', text: '{{.TrainingCompletedPercent}}' },
			{ label: 'Training completed % of targets, one decimal', text: '{{printf "%.1f" .TrainingCompletedRate}}' },
			{ label: 'Training completed % of started, rounded', text: '{{.CompletedOfStarted}}' }
		],
		'Group Breakdown': [
			{ label: 'Group rows name (Department or Position)', text: '{{.GroupsBy}}' },
			{
				label: 'Group clicked bar chart (loop)',
				text: `{{range .Groups}}
<div style="display:flex;align-items:center;gap:8px;margin:4px 0">
  <span style="width:140px">{{.Group}}</span>
  {{if lt .Clicked 0}}<span>Hidden</span>{{else}}
  <div style="flex:1;height:10px;background:#e5e7eb"><div style="width:{{printf "%.1f" .ClickedRate}}%;height:10px;background:#dc2626"></div></div>
  <span style="width:40px;text-align:right">{{.ClickedPercent}}%</span>{{end}}
</div>
{{end}}`
			},
			{
				label: 'Group rows by department, else position (loop)',
				text: `{{range .Groups}}
<tr>
  <td>{{.Group}}</td>
  <td>{{.Total}}</td>
  {{if .Suppressed}}
  <td colspan="3">Hidden (group too small)</td>
  {{else}}
  <td>{{if lt .Clicked 0}}-{{else}}{{.Clicked}} ({{.ClickedPercent}}%){{end}}</td>
  <td>{{if lt .Submitted 0}}-{{else}}{{.Submitted}} ({{.SubmittedPercent}}%){{end}}</td>
  <td>{{if lt .Reported 0}}-{{else}}{{.Reported}} ({{.ReportedPercent}}%){{end}}</td>
  {{end}}
</tr>
{{end}}`
			},
			{
				label: 'Group rows by department (loop)',
				text: `{{range .DepartmentGroups}}
<tr>
  <td>{{.Group}}</td>
  <td>{{.Total}}</td>
  {{if .Suppressed}}
  <td colspan="3">Hidden (group too small)</td>
  {{else}}
  <td>{{if lt .Clicked 0}}-{{else}}{{.Clicked}} ({{.ClickedPercent}}%){{end}}</td>
  <td>{{if lt .Submitted 0}}-{{else}}{{.Submitted}} ({{.SubmittedPercent}}%){{end}}</td>
  <td>{{if lt .Reported 0}}-{{else}}{{.Reported}} ({{.ReportedPercent}}%){{end}}</td>
  {{end}}
</tr>
{{end}}`
			},
			{
				label: 'Group rows by position (loop)',
				text: `{{range .PositionGroups}}
<tr>
  <td>{{.Group}}</td>
  <td>{{.Total}}</td>
  {{if .Suppressed}}
  <td colspan="3">Hidden (group too small)</td>
  {{else}}
  <td>{{if lt .Clicked 0}}-{{else}}{{.Clicked}} ({{.ClickedPercent}}%){{end}}</td>
  <td>{{if lt .Submitted 0}}-{{else}}{{.Submitted}} ({{.SubmittedPercent}}%){{end}}</td>
  <td>{{if lt .Reported 0}}-{{else}}{{.Reported}} ({{.ReportedPercent}}%){{end}}</td>
  {{end}}
</tr>
{{end}}`
			},
			{
				label: 'Group rows by language (loop)',
				text: `{{range .LanguageGroups}}
<tr>
  <td>{{.Group}}</td>
  <td>{{.Total}}</td>
  {{if .Suppressed}}
  <td colspan="3">Hidden (group too small)</td>
  {{else}}
  <td>{{if lt .Clicked 0}}-{{else}}{{.Clicked}} ({{.ClickedPercent}}%){{end}}</td>
  <td>{{if lt .Submitted 0}}-{{else}}{{.Submitted}} ({{.SubmittedPercent}}%){{end}}</td>
  <td>{{if lt .Reported 0}}-{{else}}{{.Reported}} ({{.ReportedPercent}}%){{end}}</td>
  {{end}}
</tr>
{{end}}`
			},
			{
				label: 'Group rows with training results (loop)',
				text: `{{range .Groups}}
<tr>
  <td>{{.Group}}</td>
  <td>{{.Total}}</td>
  {{if .Suppressed}}
  <td colspan="3">Hidden (group too small)</td>
  {{else}}
  <td>{{if lt .Clicked 0}}-{{else}}{{.Clicked}} ({{.ClickedPercent}}%){{end}}</td>
  <td>{{if lt .TrainingStarted 0}}-{{else}}{{.TrainingStarted}} ({{.TrainingStartedPercent}}%){{end}}</td>
  <td>{{if lt .TrainingCompleted 0}}-{{else}}{{.TrainingCompleted}} ({{.TrainingCompletedPercent}}%){{end}}</td>
  {{end}}
</tr>
{{end}}`
			}
		],
		// the first template's values, and every template in the loop. they are
		// filled with or without screenshots
		Template: [
			{ label: 'Domain (first template)', text: '{{.Domain}}' },
			{ label: 'Email from (first template)', text: '{{.EmailFrom}}' },
			{ label: 'Email subject (first template)', text: '{{.EmailSubject}}' },
			{ label: 'Templates (count)', text: '{{.TemplateCount}}' },
			{
				label: 'More than one template (if)',
				text: `{{if gt .TemplateCount 1}}

{{else}}

{{end}}`
			},
			{
				label: 'Template rows (loop)',
				text: `{{range .Templates}}
<tr>
  <td>{{.Number}}</td>
  <td>{{.Name}}</td>
  <td>{{.Domain}}</td>
  <td>{{.EmailFrom}}</td>
  <td>{{.EmailSubject}}</td>
</tr>
{{end}}`
			}
		],
		Screenshots: [
			{
				label: 'Email screenshot',
				text: '{{if .EmailScreenshot}}<img src="{{.EmailScreenshot}}" style="width:100%">{{end}}'
			},
			{
				label: 'Before landing page screenshot',
				text: '{{if .BeforeLandingPageScreenshot}}<img src="{{.BeforeLandingPageScreenshot}}" style="width:100%">{{end}}'
			},
			{
				label: 'Landing page screenshot',
				text: '{{if .LandingPageScreenshot}}<img src="{{.LandingPageScreenshot}}" style="width:100%">{{end}}'
			},
			{
				label: 'After landing page screenshot',
				text: '{{if .AfterLandingPageScreenshot}}<img src="{{.AfterLandingPageScreenshot}}" style="width:100%">{{end}}'
			},
			{
				label: 'Screenshots per template (loop)',
				text: `{{range $t := .TemplateScreenshots}}
<h2>Template {{$t.Number}} of {{$.TemplateCount}}: {{$t.Name}}</h2>
{{if $t.Email}}<p>From: {{$t.EmailFrom}}<br>Subject: {{$t.EmailSubject}}</p>
<img src="{{$t.Email}}" style="width:100%">{{end}}
{{if $t.BeforeLandingPage}}<img src="{{$t.BeforeLandingPage}}" style="width:100%">{{end}}
{{if $t.LandingPage}}<img src="{{$t.LandingPage}}" style="width:100%">{{end}}
{{if $t.AfterLandingPage}}<img src="{{$t.AfterLandingPage}}" style="width:100%">{{end}}
{{end}}`
			}
		],
		Recipients: [
			{
				label: 'Recipient rows (loop)',
				text: `{{range .Recipients}}
<tr>
  <td>{{.FirstName}} {{.LastName}}</td>
  <td>{{.Email}}</td>
  <td>{{.Department}}</td>
  <td>{{.Position}}</td>
  <td>{{if .ClickedLink}}Yes{{else}}No{{end}}</td>
  <td>{{if .SubmittedData}}Yes{{else}}No{{end}}</td>
  <td>{{if .Reported}}Yes{{else}}No{{end}}</td>
</tr>
{{end}}`
			}
		]
	};

	// sample data for the live preview only. the real report is rendered by Go's
	// text/template on the server; the preview engine below imitates the subset it
	// uses (fields, $ and range variables, if/else, range, compare and printf) so
	// the preview shows values, not raw tags.
	// the sample numbers are counts, and every percent and rate is worked out
	// from them the way the server does it, so the preview matches a real report
	// and the backend PDF preview (service/reportPreview.go)
	const sampleRate = (count, total) => (total ? (count / total) * 100 : 0);
	// a whole number like Go's printf "%.0f", which rounds a half to even
	const samplePct = (count, total) => {
		const v = sampleRate(count, total);
		const f = Math.floor(v);
		const d = v - f;
		return String(d > 0.5 || (d === 0.5 && f % 2 === 1) ? f + 1 : f);
	};
	// arguments in the order of the backend sample: name, total, clicked,
	// submitted, reported, training started, training completed, suppressed
	// a group rate is -1 when the count is withheld, like the server
	const sampleGroupRate = (count, total) => (count < 0 ? -1 : sampleRate(count, total));
	const sampleGroup = (Group, Total, Clicked, Submitted, Reported, TrainingStarted, TrainingCompleted, Suppressed = false) => ({
		Group,
		Total,
		Clicked,
		ClickedPercent: samplePct(Clicked, Total),
		Submitted,
		SubmittedPercent: samplePct(Submitted, Total),
		Reported,
		ReportedPercent: samplePct(Reported, Total),
		TrainingStarted,
		TrainingStartedPercent: samplePct(TrainingStarted, Total),
		TrainingCompleted,
		TrainingCompletedPercent: samplePct(TrainingCompleted, Total),
		ClickedRate: sampleGroupRate(Clicked, Total),
		SubmittedRate: sampleGroupRate(Submitted, Total),
		ReportedRate: sampleGroupRate(Reported, Total),
		TrainingStartedRate: sampleGroupRate(TrainingStarted, Total),
		TrainingCompletedRate: sampleGroupRate(TrainingCompleted, Total),
		Suppressed
	});
	const sampleDepartmentGroups = [
		sampleGroup('Engineering', 70, 21, 9, 11, 0, 0),
		sampleGroup('Sales', 49, 20, 10, 4, 0, 0),
		sampleGroup('Other (small groups)', 1, 0, 0, 0, 0, 0, true)
	];
	const samplePositionGroups = [
		sampleGroup('Head of operations', 40, 12, 5, 6, 0, 0),
		sampleGroup('Account Executive', 35, 14, 7, 3, 0, 0),
		sampleGroup('Other (small groups)', 1, 0, 0, 0, 0, 0, true)
	];
	// filled only when the recipients got more than one language
	const sampleLanguageGroups = [
		sampleGroup('English', 64, 18, 8, 5, 0, 0),
		sampleGroup('German', 41, 10, 4, 2, 0, 0),
		sampleGroup('Danish', 15, 4, 2, 1, 0, 0)
	];
	const sampleTrainingDepartmentGroups = [
		sampleGroup('Engineering', 70, 0, 0, 0, 31, 25),
		sampleGroup('Sales', 49, 0, 0, 0, 21, 16),
		sampleGroup('Other (small groups)', 1, 0, 0, 0, 0, 0, true)
	];
	const sampleTrainingLanguageGroups = [
		sampleGroup('English', 64, 0, 0, 0, 29, 23),
		sampleGroup('German', 41, 0, 0, 0, 17, 13),
		sampleGroup('Danish', 15, 0, 0, 0, 6, 5)
	];
	const sampleCounts = { targets: 120, sent: 118, opened: 74, clicked: 32, submitted: 14, reported: 8, started: 52, completed: 41 };
	// neutral placeholder image standing in for a screenshot in the preview.
	// the label is fixed text from this file, never user input
	const screenshotPlaceholder = (label) =>
		'data:image/svg+xml,' +
		encodeURIComponent(
			`<svg xmlns="http://www.w3.org/2000/svg" width="800" height="500" viewBox="0 0 800 500">` +
				`<rect width="800" height="500" fill="#f3f4f6"/>` +
				`<rect x="12" y="12" width="776" height="476" fill="none" stroke="#d1d5db" stroke-width="2" stroke-dasharray="10 8"/>` +
				`<text x="400" y="240" text-anchor="middle" font-family="sans-serif" font-size="30" fill="#6b7280">${label}</text>` +
				`<text x="400" y="282" text-anchor="middle" font-family="sans-serif" font-size="18" fill="#9ca3af">Sample placeholder</text>` +
				`</svg>`
		);
	// two templates, so the default report previews its per template section
	const sampleTemplates = [1, 2].map((n) => ({
		Number: n,
		Name: `Sample template ${n}`,
		Domain: `sample${n}.test`,
		EmailFrom: `it-support@sample${n}.test`,
		EmailSubject: `Sample subject for template ${n}`
	}));
	const sampleTemplateScreenshots = sampleTemplates.map((t) => ({
		...t,
		Email: screenshotPlaceholder(`Template ${t.Number}: email screenshot`),
		BeforeLandingPage: screenshotPlaceholder(`Template ${t.Number}: before landing page screenshot`),
		LandingPage: screenshotPlaceholder(`Template ${t.Number}: landing page screenshot`),
		AfterLandingPage: screenshotPlaceholder(`Template ${t.Number}: after landing page screenshot`)
	}));
	// a sample date as Unix time in seconds, in the browser zone
	const sampleUnix = (y, m, d, h = 0) => Math.floor(new Date(y, m - 1, d, h).getTime() / 1000);
	const reportSampleData = {
		CampaignName: 'Q1 Phishing Simulation',
		CompanyName: 'World Corp',
		ReportDate: new Date().toLocaleDateString('en-US', { month: 'long', day: 'numeric', year: 'numeric' }),
		CampaignStartDate: '2025-01-01',
		CampaignEndDate: '2025-01-31',
		CampaignClosedAt: '2025-02-01',
		DeliveryStartUnix: sampleUnix(2025, 1, 1, 9),
		DeliveryEndUnix: sampleUnix(2025, 1, 31, 16),
		ClosedUnix: sampleUnix(2025, 2, 1, 9),
		ReportUnix: Math.floor(Date.now() / 1000),
		TotalTargets: sampleCounts.targets,
		EmailsSent: sampleCounts.sent,
		EmailsOpened: sampleCounts.opened,
		ResultClicked: sampleCounts.clicked,
		ResultClickedPercent: samplePct(sampleCounts.clicked, sampleCounts.targets),
		ResultSubmitted: sampleCounts.submitted,
		ResultSubmittedPercent: samplePct(sampleCounts.submitted, sampleCounts.targets),
		ResultReported: sampleCounts.reported,
		ResultReportedPercent: samplePct(sampleCounts.reported, sampleCounts.targets),
		OpenedOfSent: samplePct(sampleCounts.opened, sampleCounts.sent),
		ClickedOfOpened: samplePct(sampleCounts.clicked, sampleCounts.opened),
		SubmittedOfClicked: samplePct(sampleCounts.submitted, sampleCounts.clicked),
		SentRate: sampleRate(sampleCounts.sent, sampleCounts.targets),
		OpenRate: sampleRate(sampleCounts.opened, sampleCounts.targets),
		ClickRate: sampleRate(sampleCounts.clicked, sampleCounts.targets),
		SubmitRate: sampleRate(sampleCounts.submitted, sampleCounts.targets),
		ReportRate: sampleRate(sampleCounts.reported, sampleCounts.targets),
		IsTraining: false,
		Anonymous: false,
		TrainingStarted: 0,
		TrainingCompleted: 0,
		TrainingStartedPercent: '0',
		TrainingCompletedPercent: '0',
		TrainingStartedRate: 0,
		TrainingCompletedRate: 0,
		StartedOfOpened: '0',
		CompletedOfStarted: '0',
		GroupsBy: 'Department',
		Groups: sampleDepartmentGroups,
		DepartmentGroups: sampleDepartmentGroups,
		PositionGroups: samplePositionGroups,
		LanguageGroups: sampleLanguageGroups,
		TemplateCount: sampleTemplates.length,
		Templates: sampleTemplates,
		Domain: sampleTemplates[0].Domain,
		EmailFrom: sampleTemplates[0].EmailFrom,
		EmailSubject: sampleTemplates[0].EmailSubject,
		TemplateScreenshots: sampleTemplateScreenshots,
		EmailScreenshot: sampleTemplateScreenshots[0].Email,
		BeforeLandingPageScreenshot: sampleTemplateScreenshots[0].BeforeLandingPage,
		LandingPageScreenshot: sampleTemplateScreenshots[0].LandingPage,
		AfterLandingPageScreenshot: sampleTemplateScreenshots[0].AfterLandingPage,
		Recipients: [
			{ FirstName: 'Alice', LastName: 'Andersen', Email: 'alice@worldcorp.test', Department: 'Research and Development', Position: 'Head of operations', ClickedLink: true, SubmittedData: true, Reported: false },
			{ FirstName: 'Bob', LastName: 'Berg', Email: 'bob@worldcorp.test', Department: 'Sales', Position: 'Account Executive', ClickedLink: true, SubmittedData: false, Reported: false },
			{ FirstName: 'Carol', LastName: 'Chan', Email: 'carol@worldcorp.test', Department: 'Finance', Position: 'Analyst', ClickedLink: false, SubmittedData: false, Reported: true }
		]
	};
	// the training report sample, the same campaign with its training results
	const reportTrainingSampleData = {
		...reportSampleData,
		CampaignName: 'Q1 Awareness Training',
		IsTraining: true,
		TrainingStarted: sampleCounts.started,
		TrainingCompleted: sampleCounts.completed,
		TrainingStartedPercent: samplePct(sampleCounts.started, sampleCounts.targets),
		TrainingCompletedPercent: samplePct(sampleCounts.completed, sampleCounts.targets),
		TrainingStartedRate: sampleRate(sampleCounts.started, sampleCounts.targets),
		TrainingCompletedRate: sampleRate(sampleCounts.completed, sampleCounts.targets),
		StartedOfOpened: samplePct(sampleCounts.started, sampleCounts.opened),
		CompletedOfStarted: samplePct(sampleCounts.completed, sampleCounts.started),
		Groups: sampleTrainingDepartmentGroups,
		DepartmentGroups: sampleTrainingDepartmentGroups,
		LanguageGroups: sampleTrainingLanguageGroups,
		Recipients: reportSampleData.Recipients.map((r, i) => ({
			...r,
			TrainingStarted: i < 2,
			TrainingCompleted: i === 0
		}))
	};

	// format a value the way Go's printf "%.Nf" would, for the preview only
	function goFormatFloat(fmt, val) {
		const m = /%\.(\d+)f/.exec(fmt);
		if (m) return (Number(val) || 0).toFixed(Number(m[1]));
		return String(val ?? '');
	}

	// Go template truthiness: false, 0, "", nil and empty lists are false
	function reportTruthy(v) {
		if (Array.isArray(v)) return v.length > 0;
		if (v !== null && typeof v === 'object') return Object.keys(v).length > 0;
		return !!v;
	}

	// the template functions the preview understands. pure value functions, no
	// code execution; anything else is left in the preview as written
	const reportFuncs = {
		not: (a) => !reportTruthy(a),
		and: (...a) => {
			const i = a.findIndex((x) => !reportTruthy(x));
			return i === -1 ? a[a.length - 1] : a[i];
		},
		or: (...a) => {
			const i = a.findIndex((x) => reportTruthy(x));
			return i === -1 ? a[a.length - 1] : a[i];
		},
		eq: (a, b) => a === b || String(a) === String(b),
		ne: (a, b) => !(a === b || String(a) === String(b)),
		lt: (a, b) => (Number(a) || 0) < (Number(b) || 0),
		le: (a, b) => (Number(a) || 0) <= (Number(b) || 0),
		gt: (a, b) => (Number(a) || 0) > (Number(b) || 0),
		ge: (a, b) => (Number(a) || 0) >= (Number(b) || 0),
		len: (a) => (Array.isArray(a) || typeof a === 'string' ? a.length : 0),
		add: (a, b) => (Number(a) || 0) + (Number(b) || 0),
		sub: (a, b) => (Number(a) || 0) - (Number(b) || 0),
		mul: (a, b) => (Number(a) || 0) * (Number(b) || 0),
		div: (a, b) => ((Number(b) || 0) === 0 ? 0 : (Number(a) || 0) / Number(b)),
		printf: (fmt, v) => goFormatFloat(fmt, v),
		date: (format, offset = 0) =>
			formatDate(new Date(Date.now() + (Number(offset) || 0) * 1000), String(format)),
		dateUnix: (format, unix) => {
			const n = Number(unix) || 0;
			return n === 0 ? '' : formatDate(new Date(n * 1000), String(format));
		}
	};

	const REPORT_UNSUPPORTED = Symbol('unsupported');
	// the deepest nesting of blocks the preview renders, and the most blocks
	// it renders in all, so nested loops can not grow without end
	const REPORT_MAX_DEPTH = 100;
	const REPORT_MAX_STEPS = 100000;

	// look up one argument: a literal, the dot, a field (.X, $.X, $t.X) or a
	// variable ($, $t). only own properties of the sample data and of the
	// variables are read
	function reportValue(tok, scope) {
		if (/^-?\d+(\.\d+)?$/.test(tok)) return Number(tok);
		if (/^"[^"]*"$/.test(tok)) return tok.slice(1, -1);
		if (tok === 'true' || tok === 'false') return tok === 'true';
		if (tok === '.') return scope.dot;
		const m = /^(\$\w*)?((?:\.\w+)*)$/.exec(tok);
		if (!m || (!m[1] && !m[2])) return REPORT_UNSUPPORTED;
		let v;
		if (m[1] === undefined) v = scope.dot;
		else if (m[1] === '$') v = scope.root;
		else {
			const name = m[1].slice(1);
			v = Object.prototype.hasOwnProperty.call(scope.vars, name) ? scope.vars[name] : undefined;
		}
		for (const key of m[2].split('.').slice(1)) {
			v =
				v !== null && typeof v === 'object' && Object.prototype.hasOwnProperty.call(v, key)
					? v[key]
					: undefined;
		}
		return v;
	}

	// evaluate one pipeline like `gt $.TemplateCount (len $.TemplateScreenshots)`.
	// returns REPORT_UNSUPPORTED for anything the preview does not know
	function evalReportExpr(expr, scope) {
		const tokens = expr.match(/"[^"]*"|\(|\)|[^\s()]+/g) || [];
		let i = 0;
		const command = () => {
			const items = [];
			while (i < tokens.length && tokens[i] !== ')') {
				if (tokens[i] === '(') {
					i += 1;
					const v = command();
					if (tokens[i] !== ')') return REPORT_UNSUPPORTED;
					i += 1;
					items.push({ value: v });
				} else {
					items.push({ tok: tokens[i] });
					i += 1;
				}
			}
			if (!items.length) return REPORT_UNSUPPORTED;
			const head = items[0];
			const isFunc =
				head.tok !== undefined && Object.prototype.hasOwnProperty.call(reportFuncs, head.tok);
			const args = (isFunc ? items.slice(1) : items).map((it) =>
				it.tok !== undefined ? reportValue(it.tok, scope) : it.value
			);
			if (args.includes(REPORT_UNSUPPORTED)) return REPORT_UNSUPPORTED;
			if (isFunc) return reportFuncs[head.tok](...args);
			return args.length === 1 ? args[0] : REPORT_UNSUPPORTED;
		};
		const value = command();
		return i === tokens.length ? value : REPORT_UNSUPPORTED;
	}

	// parse the template into text, actions and if/range/with blocks, matching
	// each {{end}} to its own opening tag so nested blocks stay balanced
	function parseReportTemplate(text) {
		// the list a still open block is appending to: its else part once
		// reached, otherwise its last branch or its body
		const openBody = (node) =>
			node.elseBody ?? (node.branches ? node.branches[node.branches.length - 1].body : node.body);
		const root = { body: [] };
		const stack = [];
		let current = root.body;
		let last = 0;
		// scanned with indexOf so the time stays linear in the template size
		for (;;) {
			const open = text.indexOf('{{', last);
			if (open === -1) break;
			const close = text.indexOf('}}', open + 2);
			if (close === -1) break;
			if (open > last) current.push({ type: 'text', value: text.slice(last, open) });
			last = close + 2;
			const raw = text.slice(open, last);
			// "{{- " and " -}}" are trim markers
			const inner = text
				.slice(open + 2, close)
				.replace(/^-\s/, '')
				.replace(/\s-$/, '')
				.trim();
			const block = stack[stack.length - 1];
			if (stack.length > REPORT_MAX_DEPTH) {
				// too deep to be a real report, the rest is shown as written
				current.push({ type: 'text', value: text.slice(open) });
				return root.body;
			}
			let k;
			if (inner.startsWith('/*')) {
				continue;
			} else if ((k = /^(if|with)\s+([\s\S]+)$/.exec(inner))) {
				const node = { type: k[1], branches: [{ expr: k[2], body: [] }], elseBody: null };
				current.push(node);
				stack.push(node);
				current = node.branches[0].body;
			} else if ((k = /^range\s+(?:(\$\w+)\s*(?:,\s*(\$\w+)\s*)?:=\s*)?([\s\S]+)$/.exec(inner))) {
				// with two variables Go binds the index first and the element second
				const node = {
					type: 'range',
					indexVar: k[2] ? k[1] : null,
					itemVar: k[2] || k[1] || null,
					expr: k[3],
					body: [],
					elseBody: null
				};
				current.push(node);
				stack.push(node);
				current = node.body;
			} else if (block && (k = /^else\s+if\s+([\s\S]+)$/.exec(inner)) && block.type === 'if') {
				const branch = { expr: k[1], body: [] };
				block.branches.push(branch);
				current = branch.body;
			} else if (block && inner === 'else') {
				block.elseBody = [];
				current = block.elseBody;
			} else if (block && inner === 'end') {
				stack.pop();
				current = stack.length ? openBody(stack[stack.length - 1]) : root.body;
			} else {
				current.push({ type: 'action', expr: inner, raw });
			}
		}
		if (last < text.length) current.push({ type: 'text', value: text.slice(last) });
		return root.body;
	}

	function renderReportNodes(nodes, scope) {
		let out = '';
		for (const node of nodes) {
			scope.steps.left -= 1;
			if (scope.steps.left < 0) {
				throw new Error('report preview too large');
			}
			if (node.type === 'text') {
				out += node.value;
			} else if (node.type === 'action') {
				const v = evalReportExpr(node.expr, scope);
				if (v === REPORT_UNSUPPORTED) out += node.raw;
				else if (v !== undefined && v !== null && typeof v !== 'object') out += String(v);
			} else if (node.type === 'if') {
				const hit = node.branches.find((b) => reportTruthy(evalReportExpr(b.expr, scope)));
				if (hit) out += renderReportNodes(hit.body, scope);
				else if (node.elseBody) out += renderReportNodes(node.elseBody, scope);
			} else if (node.type === 'with') {
				const v = evalReportExpr(node.branches[0].expr, scope);
				if (reportTruthy(v)) out += renderReportNodes(node.branches[0].body, { ...scope, dot: v });
				else if (node.elseBody) out += renderReportNodes(node.elseBody, scope);
			} else if (node.type === 'range') {
				const v = evalReportExpr(node.expr, scope);
				const items = Array.isArray(v) ? v : [];
				if (!items.length && node.elseBody) out += renderReportNodes(node.elseBody, scope);
				items.forEach((item, idx) => {
					const vars = Object.assign(Object.create(null), scope.vars);
					if (node.indexVar) vars[node.indexVar.slice(1)] = idx;
					if (node.itemVar) vars[node.itemVar.slice(1)] = item;
					out += renderReportNodes(node.body, { root: scope.root, dot: item, vars, steps: scope.steps });
				});
			}
		}
		return out;
	}

	// render the report template against the sample data. the dot and $ both
	// start at the root report data, like Go's Execute
	function renderReportPreview(text) {
		try {
			const sample = reportSample ?? (reportTraining ? reportTrainingSampleData : reportSampleData);
			return renderReportNodes(parseReportTemplate(text), {
				root: sample,
				dot: sample,
				vars: Object.create(null),
				steps: { left: REPORT_MAX_STEPS }
			});
		} catch (e) {
			// a template the preview can not render is shown as written
			return text;
		}
	}

	// the menu groups are built once from the type and the variables at mount
	// svelte-ignore state_referenced_locally
	switch (contentType) {
		case 'domain': {
			delete templates['Email'];
			delete templates['Recipient'];
			delete templates['URLs & Tracking'];
			break;
		}
		case 'email': {
			templates['URLs & Tracking'] = [...templates['URLs & Tracking'], ...emailTemplates];
			break;
		}
		case 'report': {
			delete templates['Email'];
			delete templates['Recipient'];
			delete templates['URLs & Tracking'];
			// report variables grouped into meaningful categories; keep Functions last
			const reportFunctions = templates['Functions'];
			delete templates['Functions'];
			// svelte-ignore state_referenced_locally
			Object.assign(templates, reportVariables ?? reportCategories);
			templates['Functions'] = reportFunctions;
			break;
		}
	}

	// replace the whole content from the parent while the editor is open, as the
	// editor only reads value when it mounts. keepUndo lets ctrl+z bring the old
	// content back
	export const replaceContent = (text, keepUndo = false) => {
		value = text;
		if (!editor) return;
		const model = editor.getModel();
		if (keepUndo) {
			editor.pushUndoStop();
			editor.executeEdits('replace-content', [{ range: model.getFullModelRange(), text }]);
			editor.pushUndoStop();
		} else {
			model.setValue(text);
		}
		// measure again once the new content is drawn, so lines wrap at the
		// editor width
		requestAnimationFrame(() => editor?.layout());
	};

	const insertTemplate = (text) => {
		if (editor) {
			const selection = editor.getSelection();
			editor.executeEdits('template-insert', [
				{
					range: selection,
					text: text
				}
			]);
			editor.focus();
			// updatePreview();
		}
	};

	onMount(() => {
		window.addEventListener('message', onPreviewMessage);
		document.body.classList.add('overflow-hidden');
		/* @ts-ignore */
		self.MonacoEnvironment = {
			getWorker: function (_, label) {
				if (label === 'html') {
					return new htmlWorker();
				}
				return new editorWorker();
			}
		};
		// offer rb client completions in the phishing page editor
		if (contentType === 'page') {
			ensureRbLanguageFeatures();
		}
		const editorOptions = {
			value: value,
			language: 'html',
			theme: pcDarkTheme(monaco),
			automaticLayout: true,
			minimap: {
				enabled: false
			},
			fontSize: 13,
			lineNumbers: 'on',
			folding: true,
			wordWrap: 'on',
			contextmenu: true,
			overviewRulerBorder: false,
			overviewRulerLanes: 0,
			hideCursorInOverviewRuler: true,
			scrollbar: {
				horizontal: 'hidden',
				// at the end of the code the wheel scrolls the page or modal
				alwaysConsumeMouseWheel: false
			}
		};

		/* @ts-ignore - editorOptions is not complete */
		editor = monaco.editor.create(editorContainer, editorOptions);

		// Ctrl/Cmd+S saves by submitting the surrounding form, so the editor's usual
		// save shortcut maps to the page's save action.
		editor.addCommand(monaco.KeyMod.CtrlCmd | monaco.KeyCode.KeyS, () => {
			editorContainer?.closest('form')?.requestSubmit();
		});

		// vim mode will be initialized by reactive statement if needed

		editor.getModel().onDidChangeContent((e) => {
			// the bound value follows every edit, only the preview waits
			value = editor.getValue();
			if (previewRenderDelayID) {
				clearTimeout(previewRenderDelayID);
				previewRenderDelayID = null;
			}
			previewRenderDelayID = setTimeout(() => {
				updatePreview();
			}, previewRenderDelay);
		});
		updatePreview();

		return () => {
			isDestroyed = true;
			window.removeEventListener('message', onPreviewMessage);
			if (pendingPreviewTimeoutID) clearTimeout(pendingPreviewTimeoutID);
			document.body.classList.remove('overflow-hidden');
			// properly cleanup vim mode first
			destroyVimMode();
			if (editor) {
				editor.dispose();
				monaco.editor.getModels().forEach((model) => model.dispose());
				editor = null;
			}
		};
	});

	// track vim mode state to prevent duplicate initialization
	let vimModeInstance = $state.raw(null);

	const initializeVimMode = () => {
		if (localVimMode && editor && !vimModeInstance && !isDestroyed) {
			try {
				const statusNode = vimStatusBar;
				vimModeInstance = vimModule.initVimMode(editor, statusNode);

				// integrate system clipboard with vim registers
				setupVimClipboardIntegration(editor, vimModeInstance, localVimMode, monaco);
			} catch (e) {
				console.error('vim mode not available', e);
			}
		}
	};

	const destroyVimMode = () => {
		if (vimModeInstance) {
			try {
				// cleanup clipboard integration first
				destroyVimClipboardIntegration(vimModeInstance);

				// use official monaco-vim dispose method
				vimModeInstance.dispose();
			} catch (e) {
				console.warn('Error disposing vim mode:', e);
			}

			vimModeInstance = null;
		}
	};

	// Watch for vim mode changes
	$effect.pre(() => {
		if (editor && !isDestroyed && typeof localVimMode === 'boolean') {
			if (localVimMode && !vimModeInstance) {
				// Wait for DOM updates to complete
				tick().then(() => {
					if (localVimMode && !vimModeInstance && !isDestroyed) {
						initializeVimMode();
					}
				});
			} else if (!localVimMode && vimModeInstance) {
				destroyVimMode();
			}
		}
	});

	const selectPreviewDomain = () => {
		baseURL = selectedDomain ? selectedDomain : baseURL;
		updatePreview();
	};

	// create a named iframe the preview form posts into. the sandboxed server
	// response is what isolates the content; the sandbox attribute without
	// allow-same-origin adds a second layer. a plain iframe, not a shadow root,
	// so the form can find the frame by name. it stays hidden until it is ready.
	const createPreviewIframe = () => {
		const iframe = document.createElement('iframe');
		iframe.name = previewFrameName + '-' + ++previewFrameCount;
		iframe.sandbox = 'allow-forms allow-modals allow-popups allow-scripts';
		iframe.title = 'preview';
		iframe.style.cssText =
			'position: absolute; inset: 0; height: 100%; width: 100%; border: none; background: white; visibility: hidden;';
		shadowContainer.appendChild(iframe);
		return iframe;
	};

	// show the pending preview in place of the shown one
	const showPendingPreview = () => {
		if (pendingPreviewTimeoutID) {
			clearTimeout(pendingPreviewTimeoutID);
			pendingPreviewTimeoutID = null;
		}
		if (!pendingPreviewFrame) return;
		pendingPreviewFrame.style.visibility = 'visible';
		if (previewFrame && previewFrame !== pendingPreviewFrame) previewFrame.remove();
		previewFrame = pendingPreviewFrame;
		pendingPreviewFrame = null;
	};

	// a script added to the end of the preview. it scrolls the new preview to
	// where the last one was, says when it is ready, and reports where it is
	// scrolled to. it only sends numbers, the preview stays in its own origin.
	// a scroll the user makes before the page has loaded is kept
	const previewScrollScript = (x, y) =>
		'<script>(function(){' +
		`var x=${x},y=${y},moved=false;` +
		'function send(ready){parent.postMessage({pcPreviewScroll:true,ready:ready,x:scrollX,y:scrollY},"*")}' +
		'function restore(){if(!moved&&(x||y))scrollTo(x,y)}' +
		'["wheel","touchstart","keydown","mousedown"].forEach(function(t){addEventListener(t,function(){moved=true},{passive:true})});' +
		'restore();send(true);' +
		'addEventListener("load",function(){restore();send(false)});' +
		'var queued=false;addEventListener("scroll",function(){if(queued)return;queued=true;' +
		'requestAnimationFrame(function(){queued=false;send(false)})},{passive:true});' +
		'})();<\/script>';

	// only messages from this editor's preview frames count, and only finite
	// numbers are kept
	const onPreviewMessage = (e) => {
		const d = e.data;
		if (!d || d.pcPreviewScroll !== true) return;
		const fromShown = previewFrame && e.source === previewFrame.contentWindow;
		const fromPending = pendingPreviewFrame && e.source === pendingPreviewFrame.contentWindow;
		if (!fromShown && !fromPending) return;
		if (fromPending) {
			if (d.ready === true) showPendingPreview();
			return;
		}
		const x = Number(d.x);
		const y = Number(d.y);
		if (Number.isFinite(x) && Number.isFinite(y)) {
			previewScroll = { x: Math.max(0, Math.round(x)), y: Math.max(0, Math.round(y)) };
		}
	};

	const updatePreview = async () => {
		if (isRenderingPreview) {
			return;
		}
		const v = editor.getValue() ?? value;
		value = v;
		const content = await replaceTemplateVariables(v);
		if (!shadowContainer) return;

		// the container is new after the preview was turned off and on
		if (previewFrame && previewFrame.parentNode !== shadowContainer) previewFrame = null;
		// a newer edit replaces a preview that is still loading
		if (pendingPreviewFrame) pendingPreviewFrame.remove();
		pendingPreviewFrame = createPreviewIframe();
		// a preview that never says it is ready, such as one whose html keeps the
		// added script from running, is shown anyway
		if (pendingPreviewTimeoutID) clearTimeout(pendingPreviewTimeoutID);
		pendingPreviewTimeoutID = setTimeout(showPendingPreview, 1500);

		// post the content to the backend, which returns it with a sandbox policy
		// so the preview runs isolated and still loads its own external resources
		submitPreviewForm(
			content + previewScrollScript(previewScroll.x, previewScroll.y),
			pendingPreviewFrame.name
		);
		isRenderingPreview = false;
	};

	const replaceTemplateVariables = async (text) => {
		// replace inline image cid: references with data URLs for preview in shadow DOM
		if (attachments && attachments.length > 0) {
			// find all cid: references in the text
			const cidRegex = /src=["']cid:([^"']+)["']/gi;
			const matches = [];
			let match;
			while ((match = cidRegex.exec(text)) !== null) {
				matches.push(match[1]);
			}

			// fetch and replace each cid: reference with data URL
			for (const filename of matches) {
				// find the attachment with this filename that is inline
				const attachment = attachments.find((att) => att.isInline && att.fileName === filename);
				if (attachment && attachment.id) {
					try {
						// fetch attachment content from API
						const response = await fetch(`/api/v1/attachment/${attachment.id}/content`);
						const json = await response.json();

						if (json.success && json.data && json.data.file) {
							// determine mime type from filename extension
							const ext = filename.split('.').pop().toLowerCase();
							const mimeTypes = {
								png: 'image/png',
								jpg: 'image/jpeg',
								jpeg: 'image/jpeg',
								gif: 'image/gif',
								webp: 'image/webp',
								svg: 'image/svg+xml',
								bmp: 'image/bmp'
							};
							const mimeType = mimeTypes[ext] || 'image/png';

							// create data URL from base64 data
							const dataUrl = `data:${mimeType};base64,${json.data.file}`;

							// replace cid: with data URL (escape filename for regex)
							const escapedFilename = filename.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
							text = text.replace(new RegExp(`cid:${escapedFilename}`, 'g'), dataUrl);
						}
					} catch (error) {
						console.error('Failed to fetch attachment for preview:', error);
					}
				}
			}
		}

		let param = '?id=905f286e-486b-434b-8ecc-d82456a07f7b';
		let _baseURL = `https://${baseURL}`;
		let _url = `https://${baseURL}${param}`;
		// mock direct stage links for preview; the real ones carry an encrypted state param
		let _beforeLandingPageURL = `${_url}&state=before`;
		let _landingPageURL = `${_url}&state=landing`;
		let _afterLandingPageURL = `${_url}&state=after`;
		let _qrURL = _url;

		if (text.includes('{{qr')) {
			const r = /{{qr\s+(.+?)\s+(\d+)}}/g;
			const rr = r.exec(text);
			let dotSize = 4;
			if (rr && rr[1] && rr[1] !== '.URL') {
				_qrURL = rr[1];
			}
			if (rr && rr[2]) {
				dotSize = Number(rr[2]);
			}
			const qrHash = `${_qrURL}${dotSize}`
				.split('')
				.reduce((a, b) => ((a << 5) - a + b.charCodeAt(0)) | 0, 0); // TODO add credits for hashing func
			if (previousQRHash === qrHash) {
				text = text.replace(r, (match, urlVar, size) => {
					return previousQRCode;
				});
			} else {
				const qr = await generateQR(_qrURL, dotSize);
				previousQRHash = qrHash;
				previousQRCode = qr;
				text = text.replace(r, (match, urlVar, size) => {
					return qr;
				});
			}
		}

		if (text.includes('{{urlEscape')) {
			const r = /{{urlEscape\s+(.+?)}}/g;
			text = text.replace(r, (match, v) => {
				return 'URL_ENCODED_TEXT';
			});
		}
		if (text.includes('{{randInt')) {
			const r = /{{randInt\s+(\d+)\s+(\d+)}}/g;
			text = text.replace(r, (match, min, max) => {
				min = parseInt(min, 10);
				max = parseInt(max, 10);
				return Math.floor(Math.random() * (max - min + 1) + min);
			});
		}
		if (text.includes('{{randAlpha')) {
			const r = /{{randAlpha\s+(\d+)}}/g;
			text = text.replace(r, (match, length) => {
				const alphaChars = 'abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ';
				length = parseInt(length, 10);
				if (length > 32) {
					return 'ERROR: length must be less than 32';
				}
				let result = '';
				for (let i = 0; i < length; i++) {
					result += alphaChars.charAt(Math.floor(Math.random() * alphaChars.length));
				}
				return result;
			});
		}

		// handle base64 function
		if (text.includes('{{base64')) {
			const r = /{{base64\s+"([^"]+)"}}/g;
			text = text.replace(r, (match, input) => {
				return btoa(input);
			});
		}

		// handle date function with format and optional offset
		if (text.includes('{{date')) {
			const r = /{{date\s+"([^"]+)"\s*(-?\d+)?}}/g;
			text = text.replace(r, (match, format, offset) => {
				const currentTime = new Date();
				const offsetSeconds = offset ? parseInt(offset, 10) : 0;
				const targetTime = new Date(currentTime.getTime() + offsetSeconds * 1000);

				return formatDate(targetTime, format);
			});
		}

		// handle dateUnix with a format and a Unix time in seconds
		if (text.includes('{{dateUnix')) {
			const r = /{{dateUnix\s+"([^"]+)"\s+(-?\d+)\s*}}/g;
			text = text.replace(r, (match, format, unix) => reportFuncs.dateUnix(format, unix));
		}

		// handle hostUpper on the URL variables known to the preview
		text = replaceHostUpper(text, {
			URL: _url,
			BaseURL: _baseURL,
			BeforeLandingPageURL: _beforeLandingPageURL,
			LandingPageURL: _landingPageURL,
			AfterLandingPageURL: _afterLandingPageURL
		});

		switch (contentType) {
			case 'report':
				return renderReportPreview(text);
			case 'domain':
				return text.replaceAll('{{.BaseURL}}', _baseURL);
			case 'page':
				return text
					.replaceAll('{{.FirstName}}', 'Alice')
					.replaceAll('{{.LastName}}', 'Andersen')
					.replaceAll('{{.Email}}', 'alice@worldcorp.test')
					.replaceAll('{{.To}}', 'Alice <alice@worldcorp.test>')
					.replaceAll('{{.Phone}}', '+45 13374242')
					.replaceAll('{{.ExtraIdentifier}}', 'Al1C5')
					.replaceAll('{{.Position}}', 'Head of operations')
					.replaceAll('{{.Department}}', 'Research and Development')
					.replaceAll('{{.City}}', 'Odense')
					.replaceAll('{{.Country}}', 'Denmark')
					.replaceAll('{{.Misc}}', 'Pasta')
					.replaceAll('{{.Tracker}}', '')
					.replaceAll('{{.TrackerURL}}', '')
					.replaceAll('{{.From}}', '')
					.replaceAll('{{.BaseURL}}', _baseURL)
					.replaceAll('{{.URL}}', _url)
					.replaceAll('{{.BeforeLandingPageURL}}', _beforeLandingPageURL)
					.replaceAll('{{.LandingPageURL}}', _landingPageURL)
					.replaceAll('{{.AfterLandingPageURL}}', _afterLandingPageURL)
					.replaceAll('{{MicrosoftDeviceCode}}', 'ABCD-1234')
					.replaceAll('{{MicrosoftDeviceCodeURL}}', 'https://microsoft.com/devicelogin')
					.replaceAll('{{DeviceCodeCaptured}}', 'false')
					.replace(
						/\{\{RemoteBrowserScript\s+"[^"]*"\}\}/g,
						'<!-- RemoteBrowserScript (injected at runtime) -->'
					);
			case 'email':
				return text
					.replaceAll('{{.FirstName}}', 'Alice')
					.replaceAll('{{.LastName}}', 'Andersen')
					.replaceAll('{{.Email}}', 'alice@worldcorp.test')
					.replaceAll('{{.To}}', 'Alice <alice@worldcorp.test>')
					.replaceAll('{{.Phone}}', '+45 13374242')
					.replaceAll('{{.ExtraIdentifier}}', 'Al1C5')
					.replaceAll('{{.Position}}', 'Head of operations')
					.replaceAll('{{.Department}}', 'Research and Development')
					.replaceAll('{{.City}}', 'Odense')
					.replaceAll('{{.Country}}', 'Denmark')
					.replaceAll('{{.Misc}}', 'Pasta')
					.replaceAll(
						'{{.Tracker}}',
						`<img src=\"${_baseURL}/wf/open?upn=905f286e-486b-434b-8ecc-d82456a07f7b\" alt=\"\" width=\"1\" height=\"1\" border=\"0\" style=\"height:1px !important;width:1px\" />`
					)
					.replaceAll(
						'{{.TrackerURL}}',
						`${_baseURL}/wf/open?upn=905f286e-486b-434b-8ecc-d82456a07f7b`
					)
					.replaceAll('{{.From}}', 'sender@new-order.test')
					.replaceAll('{{.BaseURL}}', _baseURL)
					.replaceAll('{{.URL}}', _url)
					.replaceAll('{{.BeforeLandingPageURL}}', _beforeLandingPageURL)
					.replaceAll('{{.LandingPageURL}}', _landingPageURL)
					.replaceAll('{{.AfterLandingPageURL}}', _afterLandingPageURL)
					.replaceAll('{{MicrosoftDeviceCode}}', 'ABCD-1234')
					.replaceAll('{{MicrosoftDeviceCodeURL}}', 'https://microsoft.com/devicelogin')
					.replaceAll('{{DeviceCodeCaptured}}', 'false');
		}
	};

	const onSetFile = (event) => {
		const file = event.target.files[0];
		const reader = new FileReader();
		reader.onload = (e) => {
			value = e.target.result.toString();
			editor.getModel().setValue(value);
			updatePreview();
		};
		reader.readAsText(file);
	};

	const openFullPagePreview = async (e) => {
		e.preventDefault();
		const v = editor.getValue();
		value = v;
		const content = await replaceTemplateVariables(v);
		// open the current content isolated in a new tab through the backend so it
		// gets its own sandbox policy and loads its own external resources
		submitPreviewForm(isA4Preview ? wrapA4Page(content) : content, '_blank');
	};

	// a page that shows the report at A4 width on a neutral backdrop. the report
	// sits in a sandboxed srcdoc frame inside the sandboxed preview response, so
	// it stays isolated and its own html and body styles are untouched
	const wrapA4Page = (html) => {
		const isDark = document.documentElement.classList.contains('dark');
		const backdrop = isDark ? '#4b5563' : '#e5e7eb';
		const srcdoc = String(html ?? '')
			.replace(/&/g, '&amp;')
			.replace(/"/g, '&quot;');
		return (
			'<!doctype html><html><head><meta charset="utf-8">' +
			'<meta name="viewport" content="width=device-width, initial-scale=1">' +
			'<title>Report Preview</title><style>' +
			`html,body{margin:0;height:100%;background:${backdrop}}` +
			'body{box-sizing:border-box;padding:24px 0}' +
			`iframe{display:block;width:${A4_WIDTH_PX}px;height:100%;margin:0 auto;border:0;` +
			'background:#fff;box-shadow:0 1px 3px rgba(0,0,0,.2),0 4px 16px rgba(0,0,0,.12)}' +
			'</style></head><body>' +
			'<iframe title="Report" sandbox="allow-forms allow-modals allow-popups allow-scripts" ' +
			`srcdoc="${srcdoc}"></iframe></body></html>`
		);
	};

	const triggerFileInput = () => {
		if (fileInputRef) {
			fileInputRef.click();
		}
	};

	// formatDate formats a date with the readable letters of the date function
	// (YmdHis style), in the browser zone. Each letter is replaced on its own,
	// the same as the server, so the output of one letter is never read again
	const MONTHS = ['January', 'February', 'March', 'April', 'May', 'June', 'July', 'August', 'September', 'October', 'November', 'December'];
	const formatDate = (date, format) => {
		const pad = (num) => num.toString().padStart(2, '0');
		const h = date.getHours();
		const letters = {
			Y: () => date.getFullYear().toString(),
			y: () => pad(date.getFullYear() % 100),
			m: () => pad(date.getMonth() + 1),
			n: () => String(date.getMonth() + 1),
			M: () => MONTHS[date.getMonth()].slice(0, 3),
			F: () => MONTHS[date.getMonth()],
			d: () => pad(date.getDate()),
			j: () => String(date.getDate()),
			H: () => pad(h),
			G: () => String(h),
			h: () => pad(h % 12 || 12),
			g: () => String(h % 12 || 12),
			i: () => pad(date.getMinutes()),
			s: () => pad(date.getSeconds()),
			A: () => (h >= 12 ? 'PM' : 'AM'),
			a: () => (h >= 12 ? 'pm' : 'am')
		};
		if (isNaN(date.getTime())) return '';
		let out = '';
		for (const ch of format) {
			out += Object.prototype.hasOwnProperty.call(letters, ch) ? letters[ch]() : ch;
		}
		return out;
	};
</script>

<div
	class="w-full min-w-0 {isExpanded ? 'z-[9000]' : 'mb-6'} col-start-1 col-end-4 flex flex-col bg-white dark:bg-gray-800 text-gray-900 dark:text-gray-100 transition-colors duration-200"
>
	<div
		class="bg-white dark:bg-gray-800 transition-colors duration-200"
		class:fixed={isExpanded}
		class:inset-0={isExpanded}
		class:z-50={isExpanded}
		class:flex={isExpanded}
		class:flex-col={isExpanded}
		style={isExpanded ? 'width: 100vw; height: 100dvh;' : ''}
		role={isExpanded ? 'dialog' : undefined}
		aria-modal={isExpanded ? 'true' : undefined}
		aria-label={isExpanded ? 'Editor' : undefined}
		onkeydown={(e) => {
			if (isExpanded && e.key === 'Escape') {
				e.stopPropagation();
				isExpanded = false;
			}
		}}
	>
		<!-- details -->
		{#if !isExpanded}
			<div
				class="flex flex-col lg:flex-row lg:items-center h-auto w-full justify-between mb-4 bg-white dark:bg-gray-800 transition-colors duration-200"
			>
				{@render children?.()}
			</div>
		{/if}
		<!-- editor controls -->
		<div
			class="flex flex-wrap items-center gap-2 w-full p-2 sm:p-3 rounded-t-md border border-b-0 border-gray-200 dark:border-gray-700 bg-gray-100 dark:bg-slate-900 transition-colors duration-200"
		>
			<div class="flex flex-wrap items-center gap-2 min-w-0 w-full sm:w-auto">
				<!-- custom file upload button -->
				<button
					type="button"
					onclick={triggerFileInput}
					class="h-8 inline-flex items-center justify-center gap-2 px-3 rounded-md border text-sm whitespace-nowrap cursor-pointer transition-colors duration-200 focus:outline-none focus-visible:ring-2 focus-visible:ring-cta-blue dark:focus-visible:ring-highlight-blue bg-white dark:bg-gray-700 text-gray-700 dark:text-gray-200 border-gray-300 dark:border-gray-600 hover:bg-gray-50 dark:hover:bg-gray-600"
				>
					<svg
						xmlns="http://www.w3.org/2000/svg"
						class="h-4 w-4"
						viewBox="0 0 20 20"
						fill="currentColor"
					>
						<path
							fill-rule="evenodd"
							d="M3 17a1 1 0 011-1h12a1 1 0 110 2H4a1 1 0 01-1-1zM6.293 6.707a1 1 0 010-1.414l3-3a1 1 0 011.414 0l3 3a1 1 0 01-1.414 1.414L11 5.414V13a1 1 0 11-2 0V5.414L7.707 6.707a1 1 0 01-1.414 0z"
							clip-rule="evenodd"
						/>
					</svg>
					<span>Load File</span>
				</button>
				<input
					bind:this={fileInputRef}
					type="file"
					onchange={onSetFile}
					accept=".html,.htm,.txt"
					class="hidden"
				/>

				<!-- template selector -->
				<select
					aria-label="Insert template"
					class="pc-select h-8 flex-1 sm:flex-none min-w-0 max-w-full text-sm dark:bg-gray-700"
					onchange={(e) => {
						const t = /** @type {HTMLSelectElement} */ (e.target);
						if (t.value) {
							insertTemplate(t.value);
							t.value = '';
						}
					}}
				>
					<option value="" hidden>Templates...</option>
					{#each Object.entries(computedTemplates) as [group, items]}
						<optgroup label={group}>
							{#each items as item}
								<option value={item.text}>{item.label}</option>
							{/each}
						</optgroup>
					{/each}
				</select>

				<!-- domain selector if available (not shown for report templates) -->
				{#if contentType !== 'report'}
					<select
						bind:value={selectedDomain}
						onchange={(e) => {
							selectedDomain = e.currentTarget.value;
							selectPreviewDomain();
						}}
						aria-label="Preview domain"
						class="pc-select h-8 min-w-0 max-w-full text-sm dark:bg-gray-700 w-full sm:w-64 text-ellipsis"
					>
						{#if domainMap.values().length}
							<option value="" class="italic">Select preview domain...</option>
							{#each domainMap.values() as domain}
								<option value={domain}>{domain}</option>
							{/each}
						{:else}
							<option value="" class="italic">No domains - Assets will not load</option>
						{/if}
					</select>
				{/if}
			</div>
			<div class="flex flex-wrap items-center gap-2 sm:ml-auto">
				<!-- vim mode toggle button -->
				<button
					type="button"
					title="Toggle vim mode (Ctrl+Alt+V)"
					aria-pressed={localVimMode}
					onclick={() => {
						vimModeEnabled.update((v) => !v);
					}}
					class="h-8 inline-flex items-center justify-center gap-2 px-3 rounded-md border text-sm whitespace-nowrap cursor-pointer transition-colors duration-200 focus:outline-none focus-visible:ring-2 focus-visible:ring-cta-blue dark:focus-visible:ring-highlight-blue {localVimMode ? 'bg-cta-blue text-white border-cta-blue font-semibold hover:bg-active-blue' : 'bg-white dark:bg-gray-700 text-gray-700 dark:text-gray-200 border-gray-300 dark:border-gray-600 hover:bg-gray-50 dark:hover:bg-gray-600'}"
				>
					<svg
						xmlns="http://www.w3.org/2000/svg"
						class="h-4 w-4"
						viewBox="0 0 20 20"
						fill="currentColor"
						aria-hidden="true"
					>
						<path d="M3 3h18v18H3V3zm2 2v14h14V5H5zm2 2h10v2H7V7zm0 4h10v2H7v-2zm0 4h6v2H7v-2z" />
					</svg>
					<span>Vim</span>
				</button>
				<!-- custom preview toggle button -->
				<button
					type="button"
					onclick={async () => {
						isPreviewVisible = !isPreviewVisible;
						previewFrame = null;
						pendingPreviewFrame = null;
						if (isPreviewVisible) {
							await tick();
							updatePreview();
						} else if (shadowContainer) {
							shadowContainer.innerHTML = '';
						}
					}}
					aria-pressed={isPreviewVisible}
					class="h-8 inline-flex items-center justify-center gap-2 px-3 rounded-md border text-sm whitespace-nowrap cursor-pointer transition-colors duration-200 focus:outline-none focus-visible:ring-2 focus-visible:ring-cta-blue dark:focus-visible:ring-highlight-blue {isPreviewVisible ? 'bg-cta-blue text-white border-cta-blue font-semibold hover:bg-active-blue' : 'bg-white dark:bg-gray-700 text-gray-700 dark:text-gray-200 border-gray-300 dark:border-gray-600 hover:bg-gray-50 dark:hover:bg-gray-600'}"
				>
					<svg
						xmlns="http://www.w3.org/2000/svg"
						class="h-4 w-4"
						viewBox="0 0 20 20"
						fill="currentColor"
					>
						<path d="M10 12a2 2 0 100-4 2 2 0 000 4z" />
						<path
							fill-rule="evenodd"
							d="M.458 10C1.732 5.943 5.522 3 10 3s8.268 2.943 9.542 7c-1.274 4.057-5.064 7-9.542 7S1.732 14.057.458 10zM14 10a4 4 0 11-8 0 4 4 0 018 0z"
							clip-rule="evenodd"
						/>
					</svg>
					<span>Preview</span>
				</button>

				<!-- open in new window button -->
				<button
					type="button"
					onclick={openFullPagePreview}
					aria-label="Open preview in new window"
					title="Open preview in new window"
					class="h-8 inline-flex items-center justify-center gap-2 px-3 rounded-md border text-sm whitespace-nowrap cursor-pointer transition-colors duration-200 focus:outline-none focus-visible:ring-2 focus-visible:ring-cta-blue dark:focus-visible:ring-highlight-blue bg-white dark:bg-gray-700 text-gray-700 dark:text-gray-200 border-gray-300 dark:border-gray-600 hover:bg-gray-50 dark:hover:bg-gray-600"
				>
					<svg
						xmlns="http://www.w3.org/2000/svg"
						class="h-4 w-4"
						viewBox="0 0 20 20"
						fill="currentColor"
					>
						<path
							fill-rule="evenodd"
							d="M4 4a2 2 0 00-2 2v8a2 2 0 002 2h12a2 2 0 002-2V8.414l-4-4H4zm.5 2a.5.5 0 00-.5.5v7a.5.5 0 00.5.5h11a.5.5 0 00.5-.5v-7a.5.5 0 00-.5-.5h-11z"
							clip-rule="evenodd"
						/>
						<path
							d="M8 6h2v2H8V6zM6 8h2v2H6V8zM8 10h2v2H8v-2zM6 12h2v2H6v-2zM10 8h2v2h-2V8zM12 6h2v2h-2V6zM10 12h2v2h-2v-2zM12 10h2v2h-2v-2z"
						/>
					</svg>
					<span class="hidden sm:inline">New Window</span>
				</button>
				<button
					type="button"
					onclick={() => (isExpanded = !isExpanded)}
					aria-expanded={isExpanded}
					aria-label={isExpanded ? 'Collapse editor' : 'Expand editor'}
					title={isExpanded ? 'Collapse editor' : 'Expand editor'}
					class="h-8 inline-flex items-center justify-center gap-2 px-3 rounded-md border text-sm whitespace-nowrap cursor-pointer transition-colors duration-200 focus:outline-none focus-visible:ring-2 focus-visible:ring-cta-blue dark:focus-visible:ring-highlight-blue bg-white dark:bg-gray-700 text-gray-700 dark:text-gray-200 border-gray-300 dark:border-gray-600 hover:bg-gray-50 dark:hover:bg-gray-600"
				>
					{#if !isExpanded}
						<!-- Expand icon -->
						<svg class="h-4 w-4" viewBox="0 0 20 20" fill="none">
							<path
								d="M4 8V4h4M16 8V4h-4M4 12v4h4M16 12v4h-4"
								stroke="currentColor"
								stroke-width="1.5"
								stroke-linecap="round"
							/>
							<path
								d="M4 4l5 5M16 4l-5 5M4 16l5-5M16 16l-5-5"
								stroke="currentColor"
								stroke-width="1.5"
								stroke-linecap="round"
							/>
						</svg>
						<span class="hidden sm:inline">Expand</span>
					{:else}
						<!-- Collapse icon -->
						<svg class="h-4 w-4" viewBox="0 0 20 20" fill="none">
							<path
								d="M9 4h-5v5M11 4h5v5M9 16h-5v-5M11 16h5v-5"
								stroke="currentColor"
								stroke-width="1.5"
								stroke-linecap="round"
							/>
							<path
								d="M9 9l-5-5M11 9l5-5M9 11l-5 5M11 11l5 5"
								stroke="currentColor"
								stroke-width="1.5"
								stroke-linecap="round"
							/>
						</svg>
						<span class="hidden sm:inline">Collapse</span>
					{/if}
				</button>
			</div>
		</div>
		<!-- editor and preview, side by side from md, stacked below -->
		<div
			class="flex flex-col md:flex-row w-full overflow-hidden {isExpanded
				? 'flex-1 min-h-0'
				: 'md:h-[var(--editor-h)]'}"
			style="--editor-h: {height}"
		>
			<div
				class="flex flex-col relative min-w-0 w-full transition-colors duration-200 {isExpanded
					? 'flex-1 min-h-0 md:h-full'
					: 'h-[var(--editor-h)] max-sm:h-60 md:h-full'} {isPreviewVisible ? 'md:w-1/2' : ''}"
			>
				<div bind:this={editorContainer} class="h-full"></div>
				{#if localVimMode}
					<div
						bind:this={vimStatusBar}
						class="absolute bottom-0 left-0 right-0 px-2 py-1 bg-gray-700 text-xs font-mono text-gray-300"
						style="height: 25px;"
					></div>
				{/if}
			</div>
			{#if isPreviewVisible}
				<div
					class="w-full md:w-1/2 min-w-0 border border-gray-300 dark:border-gray-600 transition-colors duration-200 {isA4Preview
						? 'bg-gray-200 dark:bg-gray-600'
						: 'bg-white'} {isExpanded
						? 'flex-1 min-h-0 md:h-full'
						: 'h-[var(--editor-h)] max-sm:h-60 md:h-full'}"
				>
					{#if isA4Preview}
						<!-- the page keeps its A4 width and is scaled to the pane; it
						scrolls inside its own frame -->
						<div
							class="relative h-full w-full overflow-hidden"
							bind:clientWidth={pageViewWidth}
							bind:clientHeight={pageViewHeight}
						>
							<div
								class="absolute bg-white shadow-md ring-1 ring-black/5 dark:shadow-black/40 overflow-hidden"
								style="top: {pageGap}px; left: {Math.max(
									0,
									(pageViewWidth - pageShownWidth) / 2
								)}px; width: {pageShownWidth}px; height: {pageShownHeight}px;"
							>
								<div
									bind:this={shadowContainer}
									class="relative"
									style="width: {A4_WIDTH_PX}px; height: {pageShownHeight /
										pageScale}px; transform: scale({pageScale}); transform-origin: 0 0;"
								></div>
							</div>
						</div>
					{:else}
						<div bind:this={shadowContainer} class="relative h-full w-full"></div>
					{/if}
				</div>
			{/if}
		</div>
	</div>
</div>

<style>
	:global(.monaco-editor .current-line) {
		background-color: rgba(255, 255, 255, 0.05) !important;
	}
</style>
