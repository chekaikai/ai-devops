package build

import (
	"fmt"
	"regexp"

	"github.com/pcxx/ops-platform/internal/ports"
)

var commitPattern = regexp.MustCompile("^(?:[0-9a-f]{40}|[0-9a-f]{64})$")
var digestPattern = regexp.MustCompile("^sha256:[0-9a-f]{64}$")
var pushDigest = regexp.MustCompile(`digest: (sha256:[0-9a-f]{64})(?: |$)`)

func recordBuild(spec ports.BuildSpec, commit, digest string) error {
	if !commitPattern.MatchString(commit) || !digestPattern.MatchString(digest) {
		return fmt.Errorf("构建结果缺少有效的提交或镜像摘要")
	}
	if spec.ExpectedCommit != "" && spec.ExpectedCommit != commit {
		return fmt.Errorf("构建提交与发布单不一致")
	}
	if spec.RecordBuild != nil {
		return spec.RecordBuild(commit, digest)
	}
	return nil
}
