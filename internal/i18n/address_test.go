package i18n

import (
	"go/ast"
	"go/token"
	"regexp"
	"sort"
	"strconv"
	"testing"
)

// ty is the address as «ты»: the pronouns in every case and the imperatives
// an interface is tempted by (web/src/i18n/__tests__/address.test.ts).
var ty = regexp.MustCompile(`(?i)(?:^|[^а-яё])(ты|тебя|тебе|тобой|тобою|тво(?:й|я|ё|е|и|его|ей|ему|ём|ем|им|ими|их|ю|ею)|ищи|найди|нажми|попробуй|подожди|попроси)(?:$|[^а-яё])`)

// TestServerAddressesAsVy: the server speaks to everyone, a kid too, as «вы»,
// in every string its code holds (they are all shown to people or catalog keys).
func TestServerAddressesAsVy(t *testing.T) {
	files, fset := goSources(t)
	var found []string
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			s, ok := n.(*ast.BasicLit)
			if !ok || s.Kind != token.STRING {
				return true
			}
			if v, err := strconv.Unquote(s.Value); err == nil && ty.MatchString(v) {
				found = append(found, fset.Position(s.Pos()).String()+": "+strconv.Quote(v))
			}
			return true
		})
	}
	sort.Strings(found)
	for _, f := range found {
		t.Errorf("«ты» in %s", f)
	}
}
