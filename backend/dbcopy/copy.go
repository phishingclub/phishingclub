package dbcopy

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/database/dbengine"
	"github.com/phishingclub/phishingclub/seed"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	// batchRows is the most rows of one insert
	batchRows = 1000
	// maxParams is the postgres limit of bound values in one statement
	maxParams = 65535
	// batchBytes is the most value bytes of one insert, so tables with
	// large text stay bounded in memory
	batchBytes = 4 << 20
	// progressEvery is how often a progress line is written
	progressEvery = 5 * time.Second
	// maxSeqRowID is the largest rowid a table with the seq column may
	// hold. postgres numbers the new rows of the table after the largest
	// copied one, and an int8 sequence ends at 2^63 - 1, so this leaves
	// room for 2^62 more rows.
	maxSeqRowID = int64(1) << 62
)

// notCopiedTables are application tables the copy leaves out on purpose,
// with the reason the report gives. A session would let a cookie taken from
// the kept sqlite file or one of its backups sign in on postgres, so every
// user and every company portal user signs in again after the switch.
var notCopiedTables = map[string]string{
	database.SESSION_TABLE:        "everyone signs in again on postgres",
	database.PORTAL_SESSION_TABLE: "portal users sign in again on postgres",
}

// legacyColumns are columns earlier releases made that this version no
// longer has. gorm never drops a column, so an install made by such a
// release still has them, often NOT NULL with a default, and the
// application writes the default in every new row. Their values are
// left out with a line in the report.
//   - campaign_stats: open_rate, click_rate and submission_rate from the
//     first release and report_rate from v1.3.0, REAL NOT NULL DEFAULT 0,
//     removed in v1.10.0. Fresh installs of every release up to v1.45.0
//     were compared with this version: no other column and no table was
//     removed.
var legacyColumns = map[string][]string{
	"campaign_stats": {"open_rate", "click_rate", "submission_rate", "report_rate"},
}

// isLegacyColumn is true for a column of legacyColumns
func isLegacyColumn(table, col string) bool {
	for _, c := range legacyColumns[table] {
		if c == col {
			return true
		}
	}
	return false
}

// runner holds the state of one Run
type runner struct {
	opts   Options
	report *Report
	plan   []*table
	// tables of the report by name
	tableReport map[string]*TableReport
	// baselines holds the cleaned text of installed Bait Box resources
	baselines *baselineText
}

// run is Run
func (r *runner) run(ctx context.Context) error {
	target := r.opts.Target.WithContext(ctx)
	src := r.opts.Source.WithContext(ctx)

	// the target must be empty before anything is made in it
	if err := checkTarget(target); err != nil {
		return err
	}
	r.report.SchemaMade = true
	r.logf("Building the schema in the target")
	if err := seed.MigrateSchema(target, r.opts.Logger); err != nil {
		return fmt.Errorf("building the schema: %w", err)
	}
	plan, err := buildPlan(target)
	if err != nil {
		return err
	}
	r.plan = plan
	r.tableReport = map[string]*TableReport{}
	r.report.Tables = make([]TableReport, len(plan))
	for i, t := range plan {
		r.report.Tables[i].Name = t.name
		r.report.Tables[i].NotCopied = notCopiedTables[t.name]
		r.tableReport[t.name] = &r.report.Tables[i]
	}
	extra, err := extraTargetTables(target, plan)
	if err != nil {
		return err
	}
	r.report.ExtraTarget = extra

	r.logf("Checking the sqlite database, the integrity check reads the whole file")
	err = r.whileRunning(ctx, "  still checking", func() error { return quickCheck(src) })
	if err != nil {
		return err
	}
	// the probe reads the data version on its own connection before the
	// read transaction takes its snapshot, see dataVersionProbe
	probe, err := newDataVersionProbe(ctx, r.opts.Source)
	if err != nil {
		return err
	}
	defer probe.close()
	versionBefore, err := probe.read(ctx)
	if err != nil {
		return err
	}
	srcTx := src.Begin()
	if srcTx.Error != nil {
		return srcTx.Error
	}
	// read only, nothing to keep
	defer srcTx.Rollback()

	if err := r.compareSource(srcTx); err != nil {
		return err
	}
	resources, err := installedResourceIDs(srcTx)
	if err != nil {
		return err
	}
	r.baselines = newBaselineText(resources)

	r.logf("Reading every row of the sqlite database")
	if err := r.firstPass(ctx, srcTx); err != nil {
		return err
	}
	r.report.SourceRead = true
	if len(r.report.Invalid) > 0 {
		return fmt.Errorf("%w, see the report", ErrInvalidValues)
	}
	if r.hasUnknownData() {
		return fmt.Errorf(
			"%w: tables or columns that this version does not have hold data, see the report; "+
				"use the version that made them, or remove the data from a copy of the sqlite file",
			ErrUnknownData,
		)
	}
	if r.opts.afterFirstPass != nil {
		r.opts.afterFirstPass()
	}

	tx := target.Begin()
	if tx.Error != nil {
		return tx.Error
	}
	committed := false
	defer func() {
		if !committed {
			tx.Rollback()
		}
	}()
	// a role or DSN timeout must not end a long copy
	if err := tx.Exec("SET LOCAL statement_timeout = 0").Error; err != nil {
		return err
	}
	if err := tx.Exec("SET LOCAL idle_in_transaction_session_timeout = 0").Error; err != nil {
		return err
	}

	r.logf("Copying the rows")
	maxRowID := map[string]int64{}
	for _, t := range r.plan {
		max, err := r.copyTable(ctx, srcTx, tx, t)
		if err != nil {
			return err
		}
		maxRowID[t.name] = max
	}
	if err := r.verify(tx, maxRowID); err != nil {
		return err
	}
	if err := r.rebaseBaselines(ctx, tx); err != nil {
		return err
	}
	if err := r.packagesNotClean(tx); err != nil {
		return err
	}
	// setval is not undone by a rollback, it is set again by a rerun
	for _, t := range r.plan {
		if !t.seq || maxRowID[t.name] == 0 {
			continue
		}
		err := tx.Exec(
			"SELECT setval(CAST(pg_get_serial_sequence(?, ?) AS regclass), ?)",
			t.name, database.ROW_ORDER_COLUMN, maxRowID[t.name],
		).Error
		if err != nil {
			return err
		}
	}
	versionAfter, err := probe.read(ctx)
	if err != nil {
		return err
	}
	if versionAfter != versionBefore {
		return ErrSourceChanged
	}
	if r.opts.SourceInUse != nil {
		if err := r.opts.SourceInUse(); err != nil {
			return err
		}
	}
	if err := r.opts.Lock.Held(ctx); err != nil {
		return fmt.Errorf("%w: %v", ErrLockLost, err)
	}
	if len(r.report.Orphans) > 0 && !r.opts.Force {
		return fmt.Errorf("%w, see the report; --force leaves them out", ErrOrphans)
	}
	if r.opts.DryRun {
		return nil
	}
	if err := tx.Commit().Error; err != nil {
		return err
	}
	committed = true
	r.report.Committed = true
	return nil
}

// compareSource checks the source has every table and column of the plan,
// and lists the source tables and columns the plan does not have
func (r *runner) compareSource(srcTx *gorm.DB) error {
	names, err := sourceTables(srcTx)
	if err != nil {
		return err
	}
	inSource := map[string]bool{}
	for _, n := range names {
		inSource[n] = true
	}
	planned := map[string]*table{}
	var missing []string
	for _, t := range r.plan {
		planned[t.name] = t
		if !inSource[t.name] {
			missing = append(missing, t.name)
		}
	}
	if len(missing) > 0 {
		return olderSource("tables " + strings.Join(missing, ", "))
	}
	for _, n := range names {
		if _, ok := planned[n]; ok {
			continue
		}
		u := UnknownTable{Name: n}
		// a name is only queried when it is a plain identifier
		if identifierPattern.MatchString(n) {
			rows, err := sourceRowCount(srcTx, n)
			if err != nil {
				return err
			}
			u.Rows = rows
		} else {
			// a name this command does not query is reported as holding data
			u.Rows = -1
		}
		r.report.UnknownTables = append(r.report.UnknownTables, u)
	}
	for _, t := range r.plan {
		cols, err := sourceColumns(srcTx, t.name)
		if err != nil {
			return err
		}
		types := map[string]string{}
		for _, c := range cols {
			types[c.Name] = c.Type
		}
		var missingCols []string
		for _, c := range t.read {
			typ, ok := types[c.name]
			if !ok {
				missingCols = append(missingCols, t.name+"."+c.name)
				continue
			}
			c.srcType = typ
		}
		if len(missingCols) > 0 {
			return olderSource("columns " + strings.Join(missingCols, ", "))
		}
		known := map[string]bool{}
		for _, c := range t.columns {
			known[c.name] = true
		}
		for _, c := range cols {
			if known[c.Name] {
				continue
			}
			u := UnknownColumn{Table: t.name, Column: c.Name}
			if identifierPattern.MatchString(c.Name) {
				n, err := sourceValueCount(srcTx, t.name, c.Name)
				if err != nil {
					return err
				}
				u.Values = n
			} else {
				u.Values = -1
			}
			if isLegacyColumn(t.name, c.Name) {
				r.report.LegacyColumns = append(r.report.LegacyColumns, u)
				continue
			}
			r.report.UnknownColumns = append(r.report.UnknownColumns, u)
		}
	}
	return nil
}

// olderSource is the error for a source that lacks parts of this schema
func olderSource(what string) error {
	return fmt.Errorf(
		"%w: it has no %s; start the server once on sqlite with this version, stop it, then run the copy",
		ErrSourceOlder, what,
	)
}

// hasUnknownData is true when an unknown source table or column holds data
func (r *runner) hasUnknownData() bool {
	for _, t := range r.report.UnknownTables {
		if t.Rows != 0 {
			return true
		}
	}
	for _, c := range r.report.UnknownColumns {
		if c.Values != 0 {
			return true
		}
	}
	return false
}

// scanTable reads every row of a source table in rowid order, one at a time:
// the rowid and each read column as `+col`. The unary plus keeps the value
// and its storage class but drops the declared type of the column, so mattn
// returns the stored value and converts no time or bool.
func scanTable(srcTx *gorm.DB, t *table, fn func(rowid int64, values []any) error) error {
	exprs := make([]clause.Expression, 0, len(t.read)+1)
	exprs = append(exprs, clause.Expr{SQL: "?", Vars: []any{clause.Column{Name: "rowid"}}})
	for _, c := range t.read {
		exprs = append(exprs, clause.Expr{SQL: "+?", Vars: []any{clause.Column{Name: c.name}}})
	}
	rows, err := srcTx.Raw(
		"SELECT ? FROM ? ORDER BY ?",
		clause.CommaExpression{Exprs: exprs},
		clause.Table{Name: t.name},
		clause.Column{Name: "rowid"},
	).Rows()
	if err != nil {
		return err
	}
	defer rows.Close()
	values := make([]any, len(t.read)+1)
	dest := make([]any, len(values))
	for i := range values {
		dest[i] = &values[i]
	}
	for rows.Next() {
		for i := range values {
			values[i] = nil
		}
		if err := rows.Scan(dest...); err != nil {
			return err
		}
		rowid, ok := values[0].(int64)
		if !ok {
			return fmt.Errorf("%w: %s has a rowid that is not an integer", ErrSchema, t.name)
		}
		if err := fn(rowid, values[1:]); err != nil {
			return err
		}
	}
	return rows.Err()
}

// firstPass reads and converts every row without writing anything. It
// counts the rows, the cleaned and the invalid values, and keeps the cleaned
// text of installed Bait Box resources.
func (r *runner) firstPass(ctx context.Context, srcTx *gorm.DB) error {
	last := time.Now()
	for _, t := range r.plan {
		if err := ctx.Err(); err != nil {
			return err
		}
		tr := r.tableReport[t.name]
		if tr.NotCopied != "" {
			n, err := sourceRowCount(srcTx, t.name)
			if err != nil {
				return fmt.Errorf("reading %s: %w", t.name, err)
			}
			tr.SourceRows = n
			continue
		}
		owned := r.baselines.tracks(t.name)
		var pairs [][2]string
		started := time.Now()
		err := scanTable(srcTx, t, func(rowid int64, values []any) error {
			tr.SourceRows++
			if time.Since(last) >= progressEvery {
				last = time.Now()
				rate := float64(tr.SourceRows) / time.Since(started).Seconds()
				r.logf("  %s: %d rows read, %.0f rows per second", t.name, tr.SourceRows, rate)
				if err := ctx.Err(); err != nil {
					return err
				}
			}
			if t.seq && rowid > maxSeqRowID {
				r.report.addInvalid(t.name, "rowid", invalidRowID, rowid)
			}
			pairs = pairs[:0]
			for i, c := range t.read {
				cv := convert(c, values[i])
				if cv.invalid != "" {
					r.report.addInvalid(t.name, c.name, cv.invalid, rowid)
					continue
				}
				if cv.truncated {
					r.report.TimesTruncated++
				}
				if cv.cleaned {
					item := r.report.cleanedFor(t.name, c.name)
					item.Count++
					if len(item.RowIDs) < maxExamples {
						item.RowIDs = append(item.RowIDs, rowid)
					}
					if owned {
						pairs = append(pairs, [2]string{cv.value.(string), cv.raw})
					}
				}
			}
			if len(pairs) > 0 {
				r.baselines.addRow(t, values, pairs)
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("reading %s: %w", t.name, err)
		}
	}
	return nil
}

// copyTable copies one table in batches and returns the largest rowid
// copied
func (r *runner) copyTable(ctx context.Context, srcTx, tx *gorm.DB, t *table) (int64, error) {
	tr := r.tableReport[t.name]
	if tr.NotCopied != "" {
		return 0, nil
	}
	cols := len(t.read)
	if t.seq {
		cols++
	}
	limit := batchRows
	if byParams := maxParams / cols; byParams < limit {
		limit = byParams
	}
	var (
		batch    []map[string]any
		rowids   []int64
		size     int
		maxRowID int64
		read     int64
		last     = time.Now()
		started  = time.Now()
	)
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		rows, ids, err := r.dropOrphans(tx, t, batch, rowids)
		if err != nil {
			return err
		}
		tr.Skipped += int64(len(batch) - len(rows))
		if len(rows) > 0 {
			if err := tx.Table(t.name).Create(&rows).Error; err != nil {
				if ctx.Err() != nil {
					// Run reports why the copy was stopped
					return ctx.Err()
				}
				return r.insertError(t.name, err)
			}
			tr.Copied += int64(len(rows))
			for _, id := range ids {
				if id > maxRowID {
					maxRowID = id
				}
			}
		}
		batch, rowids, size = nil, nil, 0
		return nil
	}
	err := scanTable(srcTx, t, func(rowid int64, values []any) error {
		row := make(map[string]any, cols)
		for i, c := range t.read {
			cv := convert(c, values[i])
			if cv.invalid != "" {
				// the first pass refused these, the snapshot is the same
				return fmt.Errorf("%w: %s.%s rowid %d", ErrInvalidValues, t.name, c.name, rowid)
			}
			row[c.name] = cv.value
			size += cv.size
		}
		if t.seq {
			row[database.ROW_ORDER_COLUMN] = rowid
		}
		batch = append(batch, row)
		rowids = append(rowids, rowid)
		read++
		if len(batch) >= limit || size >= batchBytes {
			if err := flush(); err != nil {
				return err
			}
		}
		if time.Since(last) >= progressEvery {
			last = time.Now()
			rate := float64(read) / time.Since(started).Seconds()
			r.logf("  %s: %d of %d rows, %.0f rows per second", t.name, read, tr.SourceRows, rate)
		}
		return ctx.Err()
	})
	if err != nil {
		return 0, err
	}
	if err := flush(); err != nil {
		return 0, err
	}
	if read != tr.SourceRows {
		return 0, fmt.Errorf("%w: %s had %d rows in the first pass and %d in the second", ErrVerify, t.name, tr.SourceRows, read)
	}
	return maxRowID, nil
}

// keyString is the text form of a foreign key value
func keyString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case int64:
		return strconv.FormatInt(x, 10)
	}
	return fmt.Sprint(v)
}

// dropOrphans removes the rows whose foreign key points at a row that is not
// in the target, which the foreign key would refuse. The parents are read in
// the copy transaction, so a parent left out earlier counts as missing and
// its children are left out too.
func (r *runner) dropOrphans(tx *gorm.DB, t *table, rows []map[string]any, rowids []int64) ([]map[string]any, []int64, error) {
	if len(t.fks) == 0 {
		return rows, rowids, nil
	}
	drop := make([]bool, len(rows))
	dropped := 0
	for _, fk := range t.fks {
		seen := map[string]bool{}
		var keys []any
		for i, row := range rows {
			v := row[fk.column]
			if drop[i] || v == nil {
				continue
			}
			k := keyString(v)
			if !seen[k] {
				seen[k] = true
				keys = append(keys, v)
			}
		}
		if len(keys) == 0 {
			continue
		}
		var found []string
		err := tx.Table(fk.parent).
			Where(dbengine.AnyOf(clause.Column{Name: fk.parentColumn}, keys)).
			Pluck(fk.parentColumn, &found).Error
		if err != nil {
			return nil, nil, err
		}
		if len(found) == len(keys) {
			continue
		}
		have := make(map[string]bool, len(found))
		for _, f := range found {
			have[f] = true
		}
		for i, row := range rows {
			v := row[fk.column]
			if drop[i] || v == nil {
				continue
			}
			if k := keyString(v); !have[k] {
				drop[i] = true
				dropped++
				r.report.addOrphan(t.name, fk, rowids[i], k)
			}
		}
	}
	if dropped == 0 {
		return rows, rowids, nil
	}
	keptRows := make([]map[string]any, 0, len(rows)-dropped)
	keptIDs := make([]int64, 0, len(rows)-dropped)
	for i := range rows {
		if !drop[i] {
			keptRows = append(keptRows, rows[i])
			keptIDs = append(keptIDs, rowids[i])
		}
	}
	return keptRows, keptIDs, nil
}

// insertError describes a refused insert by its SQLSTATE and the names
// postgres gives, never its message or detail, which can hold values
func (r *runner) insertError(table string, err error) error {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return fmt.Errorf("%w: copying %s: %v", ErrCopy, table, err)
	}
	parts := []string{"SQLSTATE " + pgErr.Code}
	if pgErr.ConstraintName != "" {
		parts = append(parts, "constraint "+pgErr.ConstraintName)
	}
	if pgErr.ColumnName != "" {
		parts = append(parts, "column "+pgErr.ColumnName)
	}
	msg := fmt.Sprintf("copying %s: %s", table, strings.Join(parts, ", "))
	if pgErr.Code == "23505" && r.report.cleanedCount(table) > 0 {
		msg += "; values of this table were cleaned of a NUL or bytes that are not UTF-8, two values that differed only " +
			"in those bytes are now the same, fix one of them in a copy of the sqlite file"
	}
	return fmt.Errorf("%w: %s", ErrCopy, msg)
}

// verify checks the row count of every table and the largest seq
func (r *runner) verify(tx *gorm.DB, maxRowID map[string]int64) error {
	for _, t := range r.plan {
		tr := r.tableReport[t.name]
		var n int64
		if err := tx.Table(t.name).Count(&n).Error; err != nil {
			return err
		}
		if tr.NotCopied != "" {
			if n != 0 {
				return fmt.Errorf("%w: %s is left out and has %d rows", ErrVerify, t.name, n)
			}
			continue
		}
		if n != tr.Copied || tr.Copied+tr.Skipped != tr.SourceRows {
			return fmt.Errorf("%w: %s has %d rows, %d were copied of %d", ErrVerify, t.name, n, tr.Copied, tr.SourceRows)
		}
		if !t.seq {
			continue
		}
		var max *int64
		err := tx.Raw("SELECT MAX(?) FROM ?", clause.Column{Name: database.ROW_ORDER_COLUMN}, clause.Table{Name: t.name}).Scan(&max).Error
		if err != nil {
			return err
		}
		got := int64(0)
		if max != nil {
			got = *max
		}
		if got != maxRowID[t.name] {
			return fmt.Errorf("%w: %s has largest %s %d, the largest copied rowid is %d", ErrVerify, t.name, database.ROW_ORDER_COLUMN, got, maxRowID[t.name])
		}
	}
	return nil
}

// whileRunning runs fn and writes a progress line every progressEvery until
// it returns, for a step that reports no progress of its own
func (r *runner) whileRunning(ctx context.Context, label string, fn func() error) error {
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		started := time.Now()
		tick := time.NewTicker(progressEvery)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-tick.C:
				r.logf("%s, %s", label, time.Since(started).Round(time.Second))
			}
		}
	}()
	err := fn()
	close(done)
	<-stopped
	return err
}
