package connector

import (
	"github.com/ascimov-hq/email/pkg/mailcat"
	"github.com/ascimov-hq/email/pkg/msgconv"
)

func categoryFor(p *msgconv.Parsed, fromSelf bool, provider mailcat.Category) mailcat.Category {
	if fromSelf {
		return mailcat.Primary
	}
	if provider.Valid() {
		return provider
	}
	return mailcat.Classify(mailcat.Input{
		From:    p.FromAddress(),
		Subject: p.Subject,
		Signals: p.Signals,
	}).Category
}
