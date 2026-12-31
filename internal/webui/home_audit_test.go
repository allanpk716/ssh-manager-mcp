package webui

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func TestHomeAuditActionsCoverSourceAuditWriters(t *testing.T) {
	roots := []string{
		filepath.Join(".."),
	}
	actions := make(map[string]bool)
	for _, root := range roots {
		collectAuditActionsFromDir(t, root, actions, false)
	}
	collectAuditActionsFromDir(t, filepath.Join("..", "mcpserver"), actions, true)
	collectAuditActionsFromDir(t, filepath.Join("..", "store"), actions, true)
	collectAuditActionsFromFile(t, filepath.Join("authority.go"), actions, false)

	missing := make([]string, 0)
	for action := range actions {
		if _, ok := homeAuditActionText[action]; !ok {
			missing = append(missing, action)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("源码写入审计但主页缺少中文说明的动作：%s", strings.Join(missing, "、"))
	}
}

func collectAuditActionsFromDir(
	t *testing.T, root string, actions map[string]bool, includeActionVariables bool,
) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() && path == filepath.Join("..", "webui") {
			return filepath.SkipDir
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		collectAuditActionsFromFile(t, path, actions, includeActionVariables)
		return nil
	})
	if err != nil {
		t.Fatalf("读取审计源码目录 %s 失败：%v", root, err)
	}
}

func collectAuditActionsFromFile(
	t *testing.T, path string, actions map[string]bool, includeActionVariables bool,
) {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatalf("解析审计源码 %s 失败：%v", path, err)
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch value := node.(type) {
		case *ast.KeyValueExpr:
			if ident, ok := value.Key.(*ast.Ident); ok && ident.Name == "Action" {
				if action, ok := basicString(value.Value); ok {
					actions[action] = true
				}
			}
		case *ast.AssignStmt:
			if !includeActionVariables {
				return true
			}
			for index, left := range value.Lhs {
				ident, ok := left.(*ast.Ident)
				if !ok || ident.Name != "action" || index >= len(value.Rhs) {
					continue
				}
				if action, ok := basicString(value.Rhs[index]); ok {
					actions[action] = true
				}
			}
		case *ast.CallExpr:
			if action := auditCallAction(value); action != "" {
				actions[action] = true
			}
		}
		return true
	})
}

func auditCallAction(call *ast.CallExpr) string {
	var name string
	switch function := call.Fun.(type) {
	case *ast.Ident:
		name = function.Name
	case *ast.SelectorExpr:
		name = function.Sel.Name
	default:
		return ""
	}
	index := -1
	switch name {
	case "OwnerAuditRow", "writeAudit", "writeProfileAudit":
		index = 0
	case "OwnerAuditRowAt", "writeAuthorityAudit":
		index = 1
	case "writeSecretAuditTx", "writeSharedStorageAuditTx", "writeSoftwareAuditTx",
		"writeTopologyAuditTx", "writeTopologyAuditSourceTx", "writeLayoutAuditTx":
		index = 2
	}
	if index < 0 || index >= len(call.Args) {
		return ""
	}
	action, _ := basicString(call.Args[index])
	return action
}

func basicString(expression ast.Expr) (string, bool) {
	literal, ok := expression.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return "", false
	}
	return strings.Trim(literal.Value, "`\""), true
}
