package service

import (
	"context"
	"errors"

	"github.com/phishingclub/phishingclub/remotebrowser"
	"go.uber.org/zap"
)

// reportBrowser launches the report browser on first use and shares it
// between the screenshots of a report and its PDF, so a report needs one
// browser launch. Callers must call close.
type reportBrowser struct {
	ctx      context.Context
	execPath string
	logger   *zap.SugaredLogger
	session  *remotebrowser.Session
	// launchErr is the error of a failed launch. Screenshots do not try again
	// after it, the PDF does.
	launchErr error
	// assets, when set, gives the PDF the files of this server's domains from
	// disk, see useAssets
	assets *reportAssets
}

// useAssets makes the PDF read the files of this server's domains from disk,
// as the screenshots do, so an image of the report does not depend on the
// server reaching itself. A file assets does not give is loaded as before.
func (b *reportBrowser) useAssets(assets *reportAssets) {
	b.assets = assets
}

func (b *reportBrowser) pdfOptions() remotebrowser.PDFOptions {
	if b.assets == nil {
		return remotebrowser.PDFOptions{}
	}
	return remotebrowser.PDFOptions{Local: b.assets.lookup}
}

func newReportBrowser(ctx context.Context, execPath string, logger *zap.SugaredLogger) *reportBrowser {
	return &reportBrowser{ctx: ctx, execPath: execPath, logger: logger}
}

// forScreenshots returns the browser, or nil when it could not be launched.
func (b *reportBrowser) forScreenshots() *remotebrowser.Session {
	if b.session != nil || b.launchErr != nil {
		return b.session
	}
	if err := b.launch(); err != nil {
		b.logger.Warnw("failed to start browser for report screenshots", "error", err)
		return nil
	}
	return b.session
}

// renderPDF renders htmlContent to PDF, launching the browser when it is not
// running yet. When the browser the screenshots used fails, the PDF is
// rendered once more on a new one, so a screenshot can not fail the report.
func (b *reportBrowser) renderPDF(htmlContent string) ([]byte, error) {
	reused := b.session != nil
	if !reused {
		if err := b.launch(); err != nil {
			return nil, err
		}
	}
	pdf, err := b.session.RenderPDF(htmlContent, b.pdfOptions())
	// a render that ran out of time may have left the browser stuck, it is
	// ended so its slot is free for the next report, and not tried again
	if errors.Is(err, context.DeadlineExceeded) {
		b.close()
		return nil, err
	}
	if err == nil || !reused || b.ctx.Err() != nil {
		return pdf, err
	}
	b.logger.Warnw("report PDF failed on the screenshot browser, trying a new one", "error", err)
	b.close()
	if err := b.launch(); err != nil {
		return nil, err
	}
	pdf, err = b.session.RenderPDF(htmlContent, b.pdfOptions())
	if errors.Is(err, context.DeadlineExceeded) {
		b.close()
	}
	return pdf, err
}

func (b *reportBrowser) launch() error {
	s, err := remotebrowser.NewSession(b.ctx, b.execPath)
	if err != nil {
		b.launchErr = err
		return err
	}
	b.session = s
	b.launchErr = nil
	return nil
}

// close stops the browser. It is safe to call more than once.
func (b *reportBrowser) close() {
	if b.session != nil {
		b.session.Close()
		b.session = nil
	}
}
