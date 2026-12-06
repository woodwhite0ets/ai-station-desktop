package actions

import _ "embed"

// unitTemplate 是 packaging/ai-stationd.service 的同内容副本。
//
// go:embed 不能引用模块目录之外的文件，所以只能放一份副本；两边一致由
// unit_test.go 的 TestUnitTemplateMatchesPackaging 守住（跑 go test 就会红）。
//
//go:embed assets/ai-stationd.service
var unitTemplate []byte

// 模板里的三个占位符（与 packaging/ai-stationd.service 完全一致）。
const (
	unitUserPlaceholder = "REPLACE_WITH_YOUR_USER"
	unitUIDPlaceholder  = "REPLACE_WITH_YOUR_UID"
)

// UnitTemplate 返回内置的单元模板。
func UnitTemplate() []byte { return append([]byte(nil), unitTemplate...) }
