package scancache

import (
	"reflect"
	"testing"

	"github.com/qxbao/bgraph/internal/model"
	"github.com/qxbao/bgraph/internal/tree"
)

func TestJVMScanCacheAndLegacyDecode(t *testing.T) {
	// Legacy encoded rows without a JVM trailer must continue to decode cleanly.
	legacy := model.ScanResult{
		Imports: []model.ImportRef{{Spec: "./a", Kind: model.ImportStatic, Line: 3}},
	}
	legacyBlob := encode(legacy)
	gotLegacy, err := decode(legacyBlob)
	if err != nil || gotLegacy.JVM != nil || len(gotLegacy.Imports) != 1 {
		t.Fatalf("legacy decode = %+v, err=%v", gotLegacy, err)
	}

	dir := t.TempDir()
	c, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	mt := tree.NewMapTree(map[string]string{
		"core/src/main/scala/Core.scala":     "package com.acme.core\nimport com.acme.util._\ncase class Core(v: Int)\n",
		"app/src/test/groovy/AppSpec.groovy": "package com.acme.app\nimport spock.lang.Specification\nclass AppSpec extends Specification { String p = '../data/in.json' }\n",
	})
	rScala, err := c.Scan(mt, "core/src/main/scala/Core.scala")
	if err != nil {
		t.Fatal(err)
	}
	rGroovy, err := c.Scan(mt, "app/src/test/groovy/AppSpec.groovy")
	if err != nil {
		t.Fatal(err)
	}
	c.Flush()
	c.Close()

	c2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()

	rScalaWarm, err := c2.Scan(mt, "core/src/main/scala/Core.scala")
	if err != nil {
		t.Fatal(err)
	}
	rGroovyWarm, err := c2.Scan(mt, "app/src/test/groovy/AppSpec.groovy")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rScalaWarm, rScala) {
		t.Errorf("scala round-trip mismatch:\ngot:  %+v (%+v)\nwant: %+v (%+v)", rScalaWarm, rScalaWarm.JVM, rScala, rScala.JVM)
	}
	if !reflect.DeepEqual(rGroovyWarm, rGroovy) || !rGroovyWarm.JVM.SpockSpec {
		t.Errorf("groovy round-trip mismatch:\ngot:  %+v (%+v)\nwant: %+v (%+v)", rGroovyWarm, rGroovyWarm.JVM, rGroovy, rGroovy.JVM)
	}
	if c2.Hits != 2 || c2.Misses != 0 {
		t.Errorf("expected 2 warm SQLite hits, got hits=%d misses=%d", c2.Hits, c2.Misses)
	}
}
