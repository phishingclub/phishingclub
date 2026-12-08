// The lists and text of the allow listing dialogs: the admin one, which adds
// notes and a breakdown per template, and the portal one with the lists only.

export const DEFENDER_URL = 'https://security.microsoft.com/advanceddelivery';
export const ALLOW_LISTING_DOCS_URL =
	'https://learn.microsoft.com/en-us/defender-office-365/advanced-delivery-policy-configure?view=o365-worldwide';
export const ALLOW_LISTING_STEPS = [
	'Go to Microsoft Defender Advanced Delivery',
	'Select the Phishing simulation tab',
	'Click Add or Edit to configure a third party phishing simulation',
	'Enter the values above in the Domain, Sending IP and Simulation URLs to allow fields'
];

// Microsoft limits on one phishing simulation policy
const LIMITS = { domains: 20, sendingIPs: 10, simulationURLs: 30, urlLength: 250 };
const URL_WHY = 'Listed so Microsoft does not open the links itself, which would show up as clicks.';
const WHOLE_DOMAIN_RISK =
	'These entries allow links to every address on these domains, so dedicated simulation domains are best.';

const overLimit = (count, limit, what) =>
	`${count} ${what} is more than the ${limit} Microsoft allows in one policy. Split the entries over more policies.`;

/**
 * The three lists of an allow listing, each with its label, values, the text
 * for an empty list and its notes. exact picks the exact simulation URL
 * entries over the whole domain ones. emptyHint is added to each empty text.
 */
export const allowListingSections = (d, exact, emptyHint = '') => {
	if (!d) return [];
	const urls = (exact ? d.simulationURLs : d.simulationDomainURLs) || [];
	const domainNotes = [];
	if (d.overLimit?.mailFromDomains) {
		domainNotes.push(overLimit(d.mailFromDomains.length, LIMITS.domains, 'domains'));
	}
	const ipNotes = [];
	if (d.overLimit?.sendingIPs) {
		ipNotes.push(overLimit(d.sendingIPs.length, LIMITS.sendingIPs, 'sending IPs'));
	}
	if ((d.sendingIPs || []).some((ip) => ip.includes(':'))) {
		ipNotes.push('IPv6 addresses can be added only with PowerShell, not in the Defender portal.');
	}
	const urlNotes = [];
	const urlOver = exact ? d.overLimit?.simulationURLs : d.overLimit?.simulationDomainURLs;
	if (urlOver) {
		urlNotes.push(
			overLimit(urls.length, LIMITS.simulationURLs, 'entries') +
				(exact ? '' : ' Each domain needs two entries.')
		);
	}
	if (d.tooLongURLs?.length) {
		urlNotes.push(
			`Left out as longer than ${LIMITS.urlLength} characters, the most Microsoft allows: ${d.tooLongURLs.join(', ')}`
		);
	}
	return [
		{
			label: 'Domain (MAIL FROM / 5321.MailFrom)',
			copyLabel: 'Domain (MAIL FROM / 5321.MailFrom)',
			values: d.mailFromDomains || [],
			empty: 'No envelope sender domain found.' + emptyHint,
			notes: domainNotes
		},
		{
			label: 'Sending IP',
			copyLabel: 'Sending IP',
			values: d.sendingIPs || [],
			empty: 'No sending IP set.' + emptyHint,
			notes: ipNotes
		},
		{
			label: 'Simulation URLs to allow',
			copyLabel: `Simulation URLs to allow (${exact ? 'exact entries' : 'whole domain entries'})`,
			values: urls,
			empty: 'No domain found.' + emptyHint,
			hints: exact ? [URL_WHY] : [URL_WHY, WHOLE_DOMAIN_RISK],
			notes: urlNotes,
			isURLs: true
		}
	];
};

/** The text Copy All puts on the clipboard. notes are { text } entries. */
export const allowListingCopyText = (name, sections, notes = []) => {
	const lines = ['Microsoft Defender Advanced Delivery, phishing simulation'];
	if (name) lines.push(name);
	lines.push('');
	for (const s of sections) {
		lines.push(`${s.copyLabel}:`);
		if (s.values.length) {
			lines.push(...s.values);
		} else {
			lines.push(`Note: ${s.empty}`);
		}
		for (const n of [...(s.hints || []), ...s.notes]) lines.push(`Note: ${n}`);
		lines.push('');
	}
	if (notes.length) {
		lines.push('Notes:');
		for (const n of notes) lines.push(`- ${n.text}`);
		lines.push('');
	}
	lines.push('Where to add these:');
	ALLOW_LISTING_STEPS.forEach((step, i) => {
		lines.push(`${i + 1}. ${step}${i === 0 ? `: ${DEFENDER_URL}` : ''}`);
	});
	lines.push('');
	lines.push(`Microsoft documentation: ${ALLOW_LISTING_DOCS_URL}`);
	return lines.join('\n');
};
