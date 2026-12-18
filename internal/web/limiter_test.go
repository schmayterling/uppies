package web

import (
	"fmt"
	"testing"
	"time"
)

func TestAttemptLimiterGroupsIPv6ClientsByPrefix(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	l := newAttemptLimiter(2)
	l.recordAttempt("2001:db8:1:2::1", now)
	l.recordAttempt("2001:db8:1:2:ffff::9", now)
	if !l.blocked("2001:db8:1:2::abcd", now) {
		t.Fatal("another address in the same /64 is not blocked")
	}
	if l.blocked("2001:db8:1:3::1", now) {
		t.Fatal("a different /64 is blocked")
	}
	l.recordAttempt("192.0.2.1", now)
	l.recordAttempt("192.0.2.1", now)
	if !l.blocked("192.0.2.1", now) || l.blocked("192.0.2.2", now) {
		t.Fatal("IPv4 clients are not limited one address at a time")
	}
}

func TestAttemptLimiterKeepsBlockedClientsWhenItFillsUp(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	l := newAttemptLimiter(1)
	for i := range maxTrackedClients - 1 {
		l.recordAttempt(fmt.Sprintf("old-client-%d", i), now.Add(-loginAttemptWindow))
	}
	l.recordAttempt("192.0.2.1", now)
	later := now.Add(loginAttemptWindow / 2)
	l.recordAttempt("198.51.100.1", later)
	if !l.blocked("192.0.2.1", later) {
		t.Fatal("filling the limiter with expired clients unblocked a live one")
	}
}
