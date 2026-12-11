package k8s

import (
	"testing"

	"gopkg.in/yaml.v3"
)

const deploymentManifest = `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: hello-docker
  namespace: default
  resourceVersion: "42"
spec:
  replicas: 1
  selector:
    matchLabels:
      app: hello-docker
  template:
    metadata:
      labels:
        app: hello-docker
    spec:
      containers:
        - name: app
          image: 192.168.2.101/demo/hello-docker:20260101010101
          ports:
            - containerPort: 80
          env:
            - name: MODE
              value: prod
            - name: TOKEN
              valueFrom:
                secretKeyRef:
                  name: app-secret
                  key: token
          resources:
            requests:
              cpu: 100m
`

func decode(t *testing.T, manifest string) map[string]any {
	t.Helper()
	var obj map[string]any
	if err := yaml.Unmarshal([]byte(manifest), &obj); err != nil {
		t.Fatalf("解析 YAML 失败: %v", err)
	}
	return obj
}

func TestApplyWorkloadFormDeployment(t *testing.T) {
	obj := decode(t, deploymentManifest)
	replicas := 3
	policy := "Always"
	ports := []WorkloadPort{{Name: "http", ContainerPort: 8080, Protocol: "TCP"}}
	env := []WorkloadEnv{
		{Name: "MODE", Value: "test"},
		{Name: "TOKEN", ValueFrom: map[string]any{"secretKeyRef": map[string]any{"name": "app-secret", "key": "token"}}},
	}
	res := WorkloadResources{Requests: map[string]string{"cpu": "200m", "memory": "128Mi"}}
	command := []string{"/bin/sh", "-c", "serve"}

	form := WorkloadForm{
		Replicas: &replicas,
		Containers: []WorkloadContainer{{
			Name: "app", Image: "192.168.2.101/demo/hello-docker:20260202020202",
			ImagePullPolicy: &policy, Ports: &ports, Env: &env, Resources: &res, Command: &command,
		}},
	}
	if err := applyWorkloadForm(obj, ResourceKind{Key: "deployments", Kind: "Deployment"}, form); err != nil {
		t.Fatalf("应用表单失败: %v", err)
	}

	if got := digAnyInt(obj); got != 3 {
		t.Fatalf("replicas = %d, 期望 3", got)
	}
	container := digMap(obj, "spec", "template", "spec", "containers", "0")
	_ = container
	containers := digSlice(obj, "spec", "template", "spec", "containers")
	if len(containers) != 1 {
		t.Fatalf("容器数量 = %d", len(containers))
	}
	c := containers[0].(map[string]any)
	if c["image"] != "192.168.2.101/demo/hello-docker:20260202020202" {
		t.Fatalf("image = %v", c["image"])
	}
	if c["imagePullPolicy"] != "Always" {
		t.Fatalf("imagePullPolicy = %v", c["imagePullPolicy"])
	}
	gotPorts := c["ports"].([]any)
	if gotPorts[0].(map[string]any)["containerPort"] != 8080 {
		t.Fatalf("ports = %v", gotPorts)
	}
	gotEnv := c["env"].([]any)
	if len(gotEnv) != 2 {
		t.Fatalf("env 数量 = %d", len(gotEnv))
	}
	// valueFrom 引用必须原样保留，不能被空 value 覆盖。
	if _, ok := gotEnv[1].(map[string]any)["valueFrom"]; !ok {
		t.Fatalf("valueFrom 丢失: %v", gotEnv[1])
	}
	if _, ok := gotEnv[1].(map[string]any)["value"]; ok {
		t.Fatalf("valueFrom 条目不应带 value: %v", gotEnv[1])
	}
	gotRes := c["resources"].(map[string]any)
	requests := gotRes["requests"].(map[string]any)
	if requests["cpu"] != "200m" || requests["memory"] != "128Mi" {
		t.Fatalf("requests = %v", requests)
	}
	if _, ok := gotRes["limits"]; ok {
		t.Fatalf("空 limits 不应写入: %v", gotRes)
	}
	// 选择器、标签等未暴露给表单的字段必须保留。
	if digMap(obj, "spec", "selector", "matchLabels")["app"] != "hello-docker" {
		t.Fatalf("selector 被破坏: %v", obj["spec"])
	}
	if objStr(obj, "metadata", "resourceVersion") != "42" {
		t.Fatalf("resourceVersion 丢失")
	}
}

func digAnyInt(obj map[string]any) int {
	switch v := obj["spec"].(map[string]any)["replicas"].(type) {
	case int:
		return v
	case float64:
		return int(v)
	}
	return 0
}

func TestApplyWorkloadFormCronJob(t *testing.T) {
	obj := decode(t, `
apiVersion: batch/v1
kind: CronJob
metadata:
  name: report
  namespace: default
spec:
  schedule: "*/5 * * * *"
  jobTemplate:
    spec:
      template:
        spec:
          restartPolicy: Never
          containers:
            - name: report
              image: busybox
`)
	schedule := "0 * * * *"
	suspend := true
	if err := applyWorkloadForm(obj, ResourceKind{Key: "cronjobs", Kind: "CronJob"}, WorkloadForm{
		Schedule: &schedule, Suspend: &suspend,
	}); err != nil {
		t.Fatalf("应用表单失败: %v", err)
	}
	if objStr(obj, "spec", "schedule") != "0 * * * *" {
		t.Fatalf("schedule = %v", objStr(obj, "spec", "schedule"))
	}
	if obj["spec"].(map[string]any)["suspend"] != true {
		t.Fatalf("suspend 未生效")
	}
	if objStr(obj, "spec", "jobTemplate", "spec", "template", "spec", "restartPolicy") != "Never" {
		t.Fatalf("pod 模板其它字段被破坏")
	}
}

func TestApplyWorkloadFormRejectsUnknownContainer(t *testing.T) {
	obj := decode(t, deploymentManifest)
	image := "x"
	err := applyWorkloadForm(obj, ResourceKind{Key: "deployments", Kind: "Deployment"}, WorkloadForm{
		Containers: []WorkloadContainer{{Name: "nope", Image: image}},
	})
	if err == nil {
		t.Fatal("期望报错，实际成功")
	}
	_ = image
}
