import papaparse from 'papaparse';

/**
 * Find the first line of a file that is not UTF-8 or holds a NUL byte. The
 * server refuses such a file on PostgreSQL, so it is sent along with the
 * import.
 * @param {File} file
 * @returns {Promise<number|null>} the line, counted from 1, or null when every line is UTF-8
 **/
export const firstNotUTF8Line = async (file) => {
	const bytes = new Uint8Array(await file.arrayBuffer());
	const decoder = new TextDecoder('utf-8', { fatal: true });
	let line = 1;
	let start = 0;
	for (let i = 0; i <= bytes.length; i++) {
		// a newline byte is never part of a longer UTF-8 character
		if (i < bytes.length && bytes[i] !== 0x0a) {
			continue;
		}
		const part = bytes.subarray(start, i);
		if (part.includes(0)) {
			return line;
		}
		try {
			decoder.decode(part);
		} catch {
			return line;
		}
		line++;
		start = i + 1;
	}
	return null;
};

/**
 * Parse CSV file to recipients
 * @param {File} file - CSV file
 * @returns {Promise<{recipients: Array<import('$lib/api/api.js').ImportRecipient>, skipped: Array<{line: number, reason: string, row: object}>, notUTF8Line: number|null}>}
 **/
export const parseCSVToRecipients = async (file) => {
	const notUTF8Line = await firstNotUTF8Line(file);
	const p = new Promise((resolve, reject) => {
		const recipients = {};
		const skipped = [];
		papaparse.parse(file, {
			header: true,
			skipEmptyLines: true,
			complete: (results) => {
				if (results.errors && results.errors.length > 0) {
					console.info('CSV import errors', results.errors);
					// track parsing errors
					results.errors.forEach((error) => {
						skipped.push({
							line: error.row + 2, // +1 for header, +1 for 0-index
							reason: `parse error: ${error.message}`,
							row: error.row
						});
					});
				}
				if (!results.data) {
					reject('No data found in CSV file');
					return;
				}
				// lowercased map of headers
				const fieldsMap = {};
				for (let i = 0; i < results.meta.fields.length; i++) {
					const field = results.meta.fields[i];
					fieldsMap[field.toLowerCase()] = field;
				}

				results.data.forEach((row, index) => {
					const email = row[fieldsMap['email']];
					if (!email) {
						skipped.push({
							line: index + 2, // +1 for header, +1 for 0-index
							reason: 'missing email',
							row: row
						});
						return;
					}
					// check if email already exists in this import (duplicate within file)
					if (recipients[email]) {
						skipped.push({
							line: index + 2,
							reason: `duplicate email in file (first occurrence at line ${recipients[email]._line})`,
							row: row
						});
						return;
					}
					recipients[email] = {
						email: email,
						phone: row[fieldsMap['phone']] ?? null,
						extraIdentifier: row[fieldsMap['extraIdentifier'.toLocaleLowerCase()]] ?? null,
						firstName: row[fieldsMap['firstname']] ?? null,
						lastName: row[fieldsMap['lastname']] ?? null,
						position: row[fieldsMap['position']] ?? null,
						department: row[fieldsMap['department']] ?? null,
						city: row[fieldsMap['city']] ?? null,
						country: row[fieldsMap['country']] ?? null,
						misc: row[fieldsMap['misc']] ?? null,
						language: row[fieldsMap['language']] ?? null,
						_line: index + 2 // track line number for duplicate detection
					};
				});

				// remove internal _line property before returning
				const recipientsList = Object.values(recipients).map((r) => {
					const { _line, ...recipient } = r;
					return recipient;
				});

				resolve({ recipients: recipientsList, skipped, notUTF8Line });
			}
		});
	});
	return await p;
};
