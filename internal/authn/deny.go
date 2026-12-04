package authn

import (
	"context"
	"time"

	"github.com/valkey-io/valkey-go"
)

// ValkeyDeny reads the deny-list identity writes to valkey-edge.
type ValkeyDeny struct{ Client valkey.Client }

// RevokedAt implements DenyList: the later of the user's and the session's revocation.
func (d ValkeyDeny) RevokedAt(ctx context.Context, sub, sid string) (time.Time, error) {
	ks, kf := DenyKeys(sub, sid)
	vals, err := d.Client.Do(ctx, d.Client.B().Mget().Key(ks, kf).Build()).ToArray()
	if err != nil {
		return time.Time{}, err
	}
	var latest time.Time
	for _, v := range vals {
		s, err := v.ToString()
		if valkey.IsValkeyNil(err) {
			continue
		}
		if t := ParseUnix(s); t.After(latest) {
			latest = t
		}
	}
	return latest, nil
}
