package jvm

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/qxbao/bgraph/internal/model"
)

func TestScanScala(t *testing.T) {
	src := `package com.acme
package core

/* outer comment
   /* nested comment with fake import fake.pkg.Nope and "fake/comment/path.json" */
   still in outer comment "another/fake.json"
*/

import scala.collection.mutable
import com.acme.shared.{Config, Codec => JsonCodec, _}
import com.acme.v3.{Alpha as A, given}
import _root_.com.acme.util.*

package nested {
  package object ops {
    val x = 'symbolLiteral
    val c = 'a'
  }
  case class Order(id: String) {
    val fixture = "../fixtures/orders.json"
    val multi = """line1
      import not.an.Import
      """
    val trailingQuotes = """hello "world""""
    val interp = s"${foo("inner/not-static")}/$id"
    val rawStatic = raw"data\items.json"
  }
}

enum Status:
  case Pending, Paid
`
	res := ScanScala([]byte(src))
	if res.Uncertain {
		t.Fatalf("unexpected Uncertain: %s", res.UncertainReason)
	}
	wantPkgs := []string{"com.acme", "com.acme.core", "com.acme.core.nested", "com.acme.core.nested.ops"}
	if !slices.Equal(res.JVM.Packages, wantPkgs) {
		t.Errorf("Packages = %v, want %v", res.JVM.Packages, wantPkgs)
	}
	wantTypes := []string{"com.acme.core.nested.ops.package", "com.acme.core.nested.Order", "com.acme.core.Status"}
	if !slices.Equal(res.JVM.Types, wantTypes) {
		t.Errorf("Types = %v, want %v", res.JVM.Types, wantTypes)
	}
	hasImport := func(spec, suffix string) bool {
		return slices.ContainsFunc(res.Imports, func(im model.ImportRef) bool {
			return im.Spec == spec && im.Suffix == suffix
		})
	}
	for _, want := range [][2]string{
		{"scala.collection.mutable", ""},
		{"com.acme.shared.Config", ""},
		{"com.acme.shared.Codec", ""},
		{"com.acme.shared", "*"},
		{"com.acme.v3.Alpha", ""},
		{"com.acme.v3", "*"},
		{"com.acme.util", "*"},
	} {
		if !hasImport(want[0], want[1]) {
			t.Errorf("missing import (%q, %q) in %+v", want[0], want[1], res.Imports)
		}
	}
	if hasImport("fake.pkg.Nope", "") || hasImport("not.an.Import", "") {
		t.Errorf("comment/string import leaked: %+v", res.Imports)
	}
	wantStrings := []string{"../fixtures/orders.json", `data\items.json`}
	if !slices.Equal(res.JVM.Strings, wantStrings) {
		t.Errorf("Strings = %v, want %v", res.JVM.Strings, wantStrings)
	}
}

func TestScanScalaUncertain(t *testing.T) {
	for name, src := range map[string]string{
		"unclosed_nested_comment": "/* a /* b */ still open",
		"unclosed_triple_string":  `val x = """hello`,
		"unclosed_single_string":  "val x = \"hello\nworld\"",
	} {
		t.Run(name, func(t *testing.T) {
			if r := ScanScala([]byte(src)); !r.Uncertain {
				t.Errorf("expected Uncertain=true for %s, got %+v", name, r)
			}
		})
	}
}

func TestScanGroovyAndSpock(t *testing.T) {
	src := `#!/usr/bin/env groovy
@groovy.transform.CompileStatic
package com.acme.checkout

import spock.lang.Specification
import com.acme.cart.*
import com.acme.pricing.PriceEngine as Engine
import static com.acme.money.Currency.USD
import static com.acme.tax.TaxRates.*

class CheckoutSpec extends Specification {
  def "calculates total using fixture and regex"() {
    given:
    def ratio = 10 / 2
    def rx = /\d+\/\d+/
    def ds = $/raw/dollar/path.txt/$
    def singleTriple = '''multiline
      import fake.SingleTriple
    '''
    def gstr = "${baseDir}/ignored.json"
    def dataPath = '../shared/testdata/cart.json'

    expect:
    ratio == 5 && rx != null && ds != null && singleTriple != null && gstr != null && dataPath != null
  }
}
`
	res := ScanGroovy([]byte(src))
	if res.Uncertain {
		t.Fatalf("unexpected Uncertain: %s", res.UncertainReason)
	}
	if !res.JVM.SpockSpec {
		t.Errorf("expected SpockSpec=true")
	}
	if !slices.Equal(res.JVM.Packages, []string{"com.acme.checkout"}) {
		t.Errorf("Packages = %v", res.JVM.Packages)
	}
	if !slices.Equal(res.JVM.Types, []string{"com.acme.checkout.CheckoutSpec"}) {
		t.Errorf("Types = %v", res.JVM.Types)
	}
	hasImport := func(spec, suffix string) bool {
		return slices.ContainsFunc(res.Imports, func(im model.ImportRef) bool {
			return im.Spec == spec && im.Suffix == suffix
		})
	}
	for _, want := range [][2]string{
		{"spock.lang.Specification", ""},
		{"com.acme.cart", "*"},
		{"com.acme.pricing.PriceEngine", ""},
		{"com.acme.money.Currency", ""},
		{"com.acme.tax.TaxRates", ""},
	} {
		if !hasImport(want[0], want[1]) {
			t.Errorf("missing import (%q, %q) in %+v", want[0], want[1], res.Imports)
		}
	}
	if hasImport("fake.SingleTriple", "") {
		t.Errorf("triple-quoted string import leaked: %+v", res.Imports)
	}
	for _, wantLit := range []string{"raw/dollar/path.txt", "../shared/testdata/cart.json"} {
		if !slices.Contains(res.JVM.Strings, wantLit) {
			t.Errorf("missing literal %q in %v", wantLit, res.JVM.Strings)
		}
	}
	for _, unwanted := range []string{`${baseDir}/ignored.json`, `\d+\/\d+`} {
		if slices.Contains(res.JVM.Strings, unwanted) {
			t.Errorf("unexpected literal %q in %v", unwanted, res.JVM.Strings)
		}
	}
}

func stripLineNumbers(r model.ScanResult) model.ScanResult {
	out := r
	out.Imports = slices.Clone(r.Imports)
	for i := range out.Imports {
		out.Imports[i].Line = 0
	}
	return out
}

func TestScalaCommentInsertionInvariance(t *testing.T) {
	base := strings.Join([]string{
		"package com.acme.inv",
		"import com.acme.dep.{Alpha, Beta => B, _}",
		"import com.acme.v3.*",
		"case class Service(name: String) {",
		`  val p = "../shared/config.yaml"`,
		"}",
	}, "\n")
	want := stripLineNumbers(ScanScala([]byte(base)))
	if want.Uncertain {
		t.Fatal(want.UncertainReason)
	}

	variants := []string{
		strings.ReplaceAll(base, " ", " /* c */ "),
		strings.ReplaceAll(base, " ", " /* outer /* nested import bogus.X */ */ "),
		strings.ReplaceAll(base, "\n", " // trailing comment import bogus.Y \"fake/path\"\n"),
	}
	for idx, v := range variants {
		got := stripLineNumbers(ScanScala([]byte(v)))
		if !reflect.DeepEqual(got, want) {
			t.Errorf("variant %d changed scan result:\ngot:  %+v (JVM=%+v)\nwant: %+v (JVM=%+v)", idx, got, got.JVM, want, want.JVM)
		}
	}
}

func TestGroovyCommentInsertionInvariance(t *testing.T) {
	base := strings.Join([]string{
		"package com.acme.spock",
		"import spock.lang.Specification",
		"import static com.acme.math.Calc.add",
		"class CalcSpec extends Specification {",
		`  String path = '../fixtures/input.csv'`,
		"}",
	}, "\n")
	want := stripLineNumbers(ScanGroovy([]byte(base)))
	if want.Uncertain || !want.JVM.SpockSpec {
		t.Fatalf("unexpected base scan: %+v (JVM=%+v)", want, want.JVM)
	}

	variants := []string{
		strings.ReplaceAll(base, " ", " /* comment import nope.Z */ "),
		strings.ReplaceAll(base, "\n", " // line comment 'fake/path.csv'\n"),
	}
	for idx, v := range variants {
		got := stripLineNumbers(ScanGroovy([]byte(v)))
		if !reflect.DeepEqual(got, want) {
			t.Errorf("variant %d changed scan result:\ngot:  %+v (JVM=%+v)\nwant: %+v (JVM=%+v)", idx, got, got.JVM, want, want.JVM)
		}
	}
}

func TestScalaInterpCustomRawAndDotTypeEdgeCases(t *testing.T) {
	src := `package com.acme.edge

val customRaw = myraw"escaped \" quote inside custom interpolator"
val nestedPlainDollar = s"${fmt("open ${ literal")}"
val charBrace = s"${str.indexOf('}')}"
val backtickBrace = s"${` + "`a}b`" + `}"
val singletonRef: Companion.type = Companion

object Companion {
  val ok = "../shared/fixture.json"
}
`
	res := ScanScala([]byte(src))
	if res.Uncertain {
		t.Fatalf("unexpected Uncertain: %s", res.UncertainReason)
	}
	wantTypes := []string{"com.acme.edge.Companion"}
	if !slices.Equal(res.JVM.Types, wantTypes) {
		t.Errorf("Types = %v, want %v", res.JVM.Types, wantTypes)
	}
	if !slices.Equal(res.JVM.Strings, []string{"../shared/fixture.json"}) {
		t.Errorf("Strings = %v, want [../shared/fixture.json]", res.JVM.Strings)
	}
}

func TestGroovyDotClassLiteralDoesNotEmitType(t *testing.T) {
	src := `package com.acme.groovy
def clazz = String.class
def iface = Runnable.interface
class RealHandler {}
`
	res := ScanGroovy([]byte(src))
	if res.Uncertain {
		t.Fatalf("unexpected Uncertain: %s", res.UncertainReason)
	}
	wantTypes := []string{"com.acme.groovy.RealHandler"}
	if !slices.Equal(res.JVM.Types, wantTypes) {
		t.Errorf("Types = %v, want %v", res.JVM.Types, wantTypes)
	}
}
