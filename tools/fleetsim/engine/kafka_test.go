package engine

import (
	"context"
	"testing"
)

func TestIAMAuthUsesDefaultCredentialChain(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIDEXAMPLE")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test-secret")
	t.Setenv("AWS_SESSION_TOKEN", "test-token")
	t.Setenv("AWS_REGION", "ap-southeast-5")
	t.Setenv("AWS_CONFIG_FILE", t.TempDir()+"/none")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", t.TempDir()+"/none")
	fn, err := iamAuth(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	a, err := fn(context.Background())
	if err != nil || a.AccessKey != "AKIDEXAMPLE" || a.SessionToken != "test-token" {
		t.Fatal(a, err)
	}
	// The client is created lazily; building it must not need a reachable broker.
	k, err := NewKafkaSink(KafkaOptions{Brokers: []string{"127.0.0.1:1"}, Topic: "t", IAM: true})
	if err != nil {
		t.Fatal(err)
	}
	k.cl.Close()
}
