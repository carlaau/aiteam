package cli

import "os"

// osHostname hostname 测试注入 seam（v0.6-M63 W-A T1，候裁 g）：生产=os.Hostname()，
// 测试替换包级变量——禁临场加 flag 破缺省面。watch 注册 body 身份上报消费点。
var osHostname = os.Hostname
