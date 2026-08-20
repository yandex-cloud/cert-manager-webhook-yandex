//go:build conformance

// The ACME conformance fixture needs etcd/kube-apiserver test assets
// (TEST_ASSET_ETCD); run with `go test -tags conformance` where they exist.

package main

import (
	"os"
	"testing"

	dns "github.com/cert-manager/cert-manager/test/acme"
)

var (
	zone = os.Getenv("TEST_ZONE_NAME")
)

func TestRunsSuite(t *testing.T) {
	fixture := dns.NewFixture(&yandexCloudDNSSolver{},
		dns.SetResolvedZone(zone),
		dns.SetAllowAmbientCredentials(false),
		dns.SetManifestPath("testdata/yandex-cloud-dns"),
		dns.SetStrict(true),
	)

	fixture.RunConformance(t)
}
