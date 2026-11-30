package google

import (
	"context"
	"fmt"
	"os"
	"testing"
)

func TestNewToken(t *testing.T) {
	data, err := os.ReadFile("xroute-473401-23530d78fc42.json")
	if err != nil {
		t.Skipf("credentials file not found: %v", err)
	}

	token, err := newToken(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println(token.AccessToken)
}
