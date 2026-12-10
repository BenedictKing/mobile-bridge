package accpool

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxRemarkRunes bounds Account.Remark: long enough for "which phone signed
// up this account", short enough to stay a card title.
const maxRemarkRunes = 40

// DisplayName is the name to show for an account: the user's remark when one
// is set, else the provider-derived Label.
func (a *Account) DisplayName() string {
	if a == nil {
		return ""
	}
	return a.remarkedOr(a.Label)
}

// remarkedOr returns the user's remark when one is set, else fallback. It is
// for places that named an account by something other than its label (an id)
// and should keep doing so unless a remark exists.
func (a *Account) remarkedOr(fallback string) string {
	if a == nil {
		return fallback
	}
	if remark := strings.TrimSpace(a.Remark); remark != "" {
		return remark
	}
	return fallback
}

// SetRemark stores the user's display name for one pooled account, or clears
// it when remark is empty. The snapshot is re-read and written under the pool
// lock, so a remark neither loses to nor overwrites a quota refresh that is
// saving the same file.
func (m *Manager) SetRemark(kind, id, remark string) error {
	if !m.supports(kind) {
		return errUnsupported(kind)
	}
	if _, err := safeID(id); err != nil {
		return err
	}
	remark, err := normalizeRemark(remark)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	acc, err := m.loadAccount(kind, id)
	if err != nil {
		return err
	}
	acc.Remark = remark
	return m.saveAccount(kind, acc)
}

// normalizeRemark trims surrounding whitespace and rejects names that are too
// long or carry control characters (a display name is always a single line).
func normalizeRemark(remark string) (string, error) {
	remark = strings.TrimSpace(remark)
	if utf8.RuneCountInString(remark) > maxRemarkRunes {
		return "", fmt.Errorf("备注名最多 %d 个字", maxRemarkRunes)
	}
	if strings.IndexFunc(remark, unicode.IsControl) >= 0 {
		return "", errors.New("备注名不能包含换行或控制字符")
	}
	return remark, nil
}
