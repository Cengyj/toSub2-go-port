package config

import "testing"

func TestExplicitZeroProxyAttemptBudgetAndUninitializedConfiguration(t *testing.T) {
	t.Setenv("CHATGPT_PROXY_MAX_ATTEMPTS", "")
	cfg, err := Parse(nil)
	if err != nil || cfg.ProxyMaxAttempts != 10 || cfg.ProxyMaxAttemptsSet {
		t.Fatal("unset proxy budget lost default", err)
	}
	t.Setenv("CHATGPT_PROXY_MAX_ATTEMPTS", "0")
	cfg, err = Parse(nil)
	if err != nil || cfg.ProxyMaxAttempts != 0 || !cfg.ProxyMaxAttemptsSet {
		t.Fatal("explicit zero proxy budget was replaced", err)
	}
	for _, value := range []string{"0", "101"} {
		cfg, err = Parse([]string{"--proxy-max-attempts=" + value})
		if err != nil || !cfg.ProxyMaxAttemptsSet {
			t.Fatal("legacy nonnegative proxy budget rejected", err)
		}
	}
	for _, value := range []string{"-1", "invalid"} {
		t.Setenv("CHATGPT_PROXY_MAX_ATTEMPTS", value)
		cfg, err = Parse(nil)
		if err != nil || cfg.ProxyMaxAttempts != 10 || cfg.ProxyMaxAttemptsSet {
			t.Fatal("invalid legacy env did not restore default", err)
		}
	}
	if (Config{}).ProxyMaxAttemptsSet {
		t.Fatal("zero value mistaken for explicit budget")
	}
}

func TestSMSPollingUsesOnlyCurrentNonnegativeSettings(t *testing.T) {
	t.Setenv("LUBAN_SMS_POLL_INTERVAL_MS", "1")
	t.Setenv("LUBAN_SMS_POLL_TIMEOUT_MS", "2")
	for _, value := range []string{"", "-1", " ", "invalid", "0", "250"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("SMS_POLL_INTERVAL_MS", value)
			t.Setenv("SMS_POLL_TIMEOUT_MS", value)
			cfg, err := Parse(nil)
			if err != nil {
				t.Fatal(err)
			}
			interval, timeout, explicit := 3000, 600000, false
			switch value {
			case "0":
				interval, timeout, explicit = 0, 0, true
			case "250":
				interval, timeout, explicit = 250, 250, true
			}
			if cfg.SMSPollIntervalMS != interval || cfg.SMSPollTimeoutMS != timeout ||
				cfg.SMSPollIntervalSet != explicit || cfg.SMSPollTimeoutSet != explicit {
				t.Fatal("unexpected polling preference or obsolete environment override")
			}
		})
	}
}

func TestLegacyConnectionBackoffBaseAndExplicitOverride(t *testing.T) {
	t.Setenv("PROXY_CONNECTION_RETRY_BASE_MS", "4500")
	t.Setenv("CHATGPT_SAME_PROXY_CONNECTION_RETRY_DELAY_MS", "")
	cfg, err := Parse(nil)
	if err != nil || cfg.ProxyConnectionRetryBaseMS != 4500 || cfg.SameProxyRetryDelayMS != 4500 || cfg.SameProxyRetryDelaySet {
		t.Fatal("legacy base ignored", err)
	}
	for _, value := range []string{"0", "-5"} {
		t.Setenv("PROXY_CONNECTION_RETRY_BASE_MS", value)
		cfg, err = Parse(nil)
		if err != nil || cfg.ProxyConnectionRetryBaseMS != 1 || cfg.SameProxyRetryDelayMS != 1 {
			t.Fatal("legacy minimum 1 ms changed", err)
		}
	}
	t.Setenv("PROXY_CONNECTION_RETRY_BASE_MS", "4500")
	for _, value := range []string{"0", "80"} {
		t.Setenv("CHATGPT_SAME_PROXY_CONNECTION_RETRY_DELAY_MS", value)
		cfg, err = Parse(nil)
		if err != nil || !cfg.SameProxyRetryDelaySet {
			t.Fatal("explicit new override lost", err)
		}
		if value == "0" && cfg.SameProxyRetryDelayMS != 0 {
			t.Fatal("zero connection delay lost")
		}
		if value == "80" && cfg.SameProxyRetryDelayMS != 80 {
			t.Fatal("connection delay override lost")
		}
	}
}
