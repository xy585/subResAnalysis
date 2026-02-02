package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/kubectl/pkg/scheme"
)

// SubResourceCapability 子资源能力分析结果
type SubResourceCapability struct {
	SubResourceAPI string              `json:"subResourceAPI"`
	Capabilities   map[string][]string `json:"capabilities"` // verb -> fields
}

// APIInfo 子资源API信息
type APIInfo struct {
	Group       string
	Version     string
	Resource    string
	Namespace   string
	Name        string
	SubResource string
}

// AnalyzeSubResourceCapability 分析子资源能力
func AnalyzeSubResourceCapability(subResourceAPI string, verbs []string) (*SubResourceCapability, error) {
	// 解析子资源API
	apiInfo, err := parseSubResourceAPI(subResourceAPI)
	if err != nil {
		return nil, fmt.Errorf("failed to parse sub-resource API: %w", err)
	}

	// 创建Kubernetes客户端
	config, err := getK8sConfig()
	if err != nil {
		return nil, fmt.Errorf("failed to get k8s config: %w", err)
	}

	dynamicClient, err := dynamic.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("failed to create dynamic client: %w", err)
	}

	restClient := dynamicClient.Resource(schema.GroupVersionResource{
		Group:    apiInfo.Group,
		Version:  apiInfo.Version,
		Resource: apiInfo.Resource,
	})

	ctx := context.Background()

	// 获取原始资源对象
	var rawObject *unstructured.Unstructured
	if apiInfo.Namespace != "" {
		rawObject, err = restClient.Namespace(apiInfo.Namespace).Get(ctx, apiInfo.Name, metav1.GetOptions{})
	} else {
		rawObject, err = restClient.Get(ctx, apiInfo.Name, metav1.GetOptions{})
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get resource: %w", err)
	}

	// 初始化结果
	cap := &SubResourceCapability{
		SubResourceAPI: subResourceAPI,
		Capabilities:   make(map[string][]string),
	}

	// 分析每个verb的能力
	for _, verb := range verbs {
		verb = strings.ToUpper(verb)
		cap.Capabilities[verb] = []string{}

		switch verb {
		case "GET":
			fields, err := analyzeGetCapability(config, apiInfo)
			if err != nil {
				log.Printf("failed to analyze GET capability: %v", err)
				continue
			}
			cap.Capabilities[verb] = fields

		case "UPDATE", "PUT":
			fields, err := analyzeUpdateCapability(config, apiInfo, rawObject)
			if err != nil {
				log.Printf("failed to analyze UPDATE capability: %v", err)
				continue
			}
			cap.Capabilities[verb] = fields

		case "PATCH":
			fields, err := analyzePatchCapability(config, apiInfo, rawObject)
			if err != nil {
				log.Printf("failed to analyze PATCH capability: %v", err)
				continue
			}
			cap.Capabilities[verb] = fields
		}
	}

	return cap, nil
}

// analyzeGetCapability 分析GET能力
func analyzeGetCapability(config *rest.Config, apiInfo *APIInfo) ([]string, error) {
	// 构建子资源请求路径
	path := buildSubResourcePath(apiInfo)

	// 发送GET请求
	result, err := sendSubResourceRequest(config, apiInfo, path, "GET", nil)
	if err != nil {
		return nil, fmt.Errorf("failed to send GET request: %w", err)
	}

	// 提取一级字段
	fields := extractTopLevelFields(result)
	return fields, nil
}

// analyzeUpdateCapability 分析UPDATE能力
func analyzeUpdateCapability(config *rest.Config, apiInfo *APIInfo, rawObject *unstructured.Unstructured) ([]string, error) {
	fields := []string{}
	data := rawObject.Object

	// DFS分析
	dfsAnalyze(config, apiInfo, data, []string{}, "UPDATE", &fields)

	return fields, nil
}

// analyzePatchCapability 分析PATCH能力
func analyzePatchCapability(config *rest.Config, apiInfo *APIInfo, rawObject *unstructured.Unstructured) ([]string, error) {
	fields := []string{}
	data := rawObject.Object

	// DFS分析
	dfsAnalyze(config, apiInfo, data, []string{}, "PATCH", &fields)

	return fields, nil
}

// dfsAnalyze DFS递归分析字段修改能力
func dfsAnalyze(config *rest.Config, apiInfo *APIInfo, jsonObject interface{}, fieldPath []string, verb string, result *[]string) {
	switch obj := jsonObject.(type) {
	case map[string]interface{}:
		for field, value := range obj {
			newPath := append(fieldPath, field)

			// 如果是简单类型，尝试修改
			switch v := value.(type) {
			case string:
				if testFieldModification(config, apiInfo, jsonObject, newPath, v+"1", verb) {
					*result = append(*result, strings.Join(newPath, "."))
				}
			case int, int64, float64, bool:
				// 也可以测试数值和布尔类型
				if testFieldModification(config, apiInfo, jsonObject, newPath, v, verb) {
					*result = append(*result, strings.Join(newPath, "."))
				}
			case map[string]interface{}, []interface{}:
				// 递归处理嵌套对象和数组
				dfsAnalyze(config, apiInfo, value, newPath, verb, result)
			}
		}

	case []interface{}:
		// 处理数组
		for i, item := range obj {
			newPath := append(fieldPath, fmt.Sprintf("[%d]", i))
			dfsAnalyze(config, apiInfo, item, newPath, verb, result)
		}
	}
}

// testFieldModification 测试字段修改能力
func testFieldModification(config *rest.Config, apiInfo *APIInfo, originalObject interface{}, fieldPath []string, newValue interface{}, verb string) bool {
	var reqData []byte
	var err error

	path := buildSubResourcePath(apiInfo)

	if verb == "UPDATE" {
		// 构造完整的UPDATE数据
		reqData, err = buildUpdateData(originalObject, fieldPath, newValue)
	} else if verb == "PATCH" {
		// 构造JSON Patch数据
		reqData, err = buildPatchData(fieldPath, newValue)
	}

	if err != nil {
		return false
	}

	// 发送请求
	respData, err := sendSubResourceRequest(config, apiInfo, path, verb, reqData)
	if err != nil {
		return false
	}

	// 解析响应，检查字段是否真的被修改
	var respObj map[string]interface{}
	if err := json.Unmarshal(respData, &respObj); err != nil {
		return false
	}

	// 获取响应中的字段值
	actualValue := getNestedField(respObj, fieldPath)
	if actualValue == nil {
		return false
	}

	// 比较实际值与期望值
	return compareValues(actualValue, newValue)
}

// getNestedField 获取嵌套字段值
func getNestedField(obj map[string]interface{}, fieldPath []string) interface{} {
	if len(fieldPath) == 0 {
		return nil
	}

	if len(fieldPath) == 1 {
		return obj[fieldPath[0]]
	}

	// 递归处理
	field := fieldPath[0]
	value, ok := obj[field]
	if !ok {
		return nil
	}

	if nested, ok := value.(map[string]interface{}); ok {
		return getNestedField(nested, fieldPath[1:])
	}

	return nil
}

// compareValues 比较两个值是否相等
func compareValues(actual, expected interface{}) bool {
	// 处理类型转换问题
	switch exp := expected.(type) {
	case string:
		// 对于字符串类型，检查是否包含测试后缀
		if act, ok := actual.(string); ok {
			// 如果期望值是原值+"_test"，检查实际值是否包含"_test"
			if strings.HasSuffix(exp, "_test") {
				return strings.Contains(act, "_test") || act == exp
			}
			return act == exp
		}
	case int:
		// 处理数值类型（JSON可能解析为float64）
		if act, ok := actual.(float64); ok {
			return int(act) == exp
		}
		if act, ok := actual.(int64); ok {
			return int(act) == exp
		}
		if act, ok := actual.(int); ok {
			return act == exp
		}
	case int64:
		if act, ok := actual.(float64); ok {
			return int64(act) == exp
		}
		if act, ok := actual.(int64); ok {
			return act == exp
		}
	case float64:
		if act, ok := actual.(float64); ok {
			return act == exp
		}
	case bool:
		if act, ok := actual.(bool); ok {
			return act == exp
		}
	}

	// 默认使用字符串比较
	return fmt.Sprintf("%v", actual) == fmt.Sprintf("%v", expected)
}

// buildUpdateData 构造UPDATE请求数据
func buildUpdateData(originalObject interface{}, fieldPath []string, newValue interface{}) ([]byte, error) {
	// 深拷贝原始对象
	data, err := json.Marshal(originalObject)
	if err != nil {
		return nil, err
	}

	var obj map[string]interface{}
	if err := json.Unmarshal(data, &obj); err != nil {
		return nil, err
	}

	// 修改指定字段
	setNestedField(obj, fieldPath, newValue)

	return json.Marshal(obj)
}

// buildPatchData 构造PATCH请求数据 (Strategic Merge Patch格式)
func buildPatchData(fieldPath []string, newValue interface{}) ([]byte, error) {
	// 构造嵌套的JSON对象，而不是用点连接的字符串
	// 例如: ["status", "phase"] -> {"status": {"phase": "value"}}
	patch := make(map[string]interface{})
	buildNestedPatch(patch, fieldPath, newValue)
	return json.Marshal(patch)
}

// buildNestedPatch 递归构建嵌套的patch对象
func buildNestedPatch(obj map[string]interface{}, fieldPath []string, value interface{}) {
	if len(fieldPath) == 0 {
		return
	}

	if len(fieldPath) == 1 {
		obj[fieldPath[0]] = value
		return
	}

	// 创建嵌套对象
	field := fieldPath[0]
	if _, ok := obj[field]; !ok {
		obj[field] = make(map[string]interface{})
	}

	if nested, ok := obj[field].(map[string]interface{}); ok {
		buildNestedPatch(nested, fieldPath[1:], value)
	}
}

// setNestedField 设置嵌套字段值
func setNestedField(obj map[string]interface{}, fieldPath []string, value interface{}) {
	if len(fieldPath) == 0 {
		return
	}

	if len(fieldPath) == 1 {
		obj[fieldPath[0]] = value
		return
	}

	// 递归处理
	field := fieldPath[0]
	if _, ok := obj[field]; !ok {
		obj[field] = make(map[string]interface{})
	}

	if nested, ok := obj[field].(map[string]interface{}); ok {
		setNestedField(nested, fieldPath[1:], value)
	}
}

// extractTopLevelFields 提取一级字段
func extractTopLevelFields(data []byte) []string {
	var obj map[string]interface{}
	if err := json.Unmarshal(data, &obj); err != nil {
		return []string{}
	}

	fields := []string{}
	for field := range obj {
		fields = append(fields, field)
	}
	return fields
}

// parseSubResourceAPI 解析子资源API路径
func parseSubResourceAPI(api string) (*APIInfo, error) {
	// 示例: /api/v1/namespaces/default/pods/nginx/status
	// 示例: /apis/apps/v1/namespaces/default/deployments/nginx/scale

	parts := strings.Split(strings.Trim(api, "/"), "/")
	if len(parts) < 4 {
		return nil, fmt.Errorf("invalid sub-resource API format")
	}

	info := &APIInfo{}

	if parts[0] == "api" {
		// Core API: /api/v1/...
		info.Group = ""
		info.Version = parts[1]
		parts = parts[2:]
	} else if parts[0] == "apis" {
		// Named API: /apis/apps/v1/...
		info.Group = parts[1]
		info.Version = parts[2]
		parts = parts[3:]
	} else {
		return nil, fmt.Errorf("unknown API prefix")
	}

	// 解析namespace和资源
	if parts[0] == "namespaces" && len(parts) >= 4 {
		info.Namespace = parts[1]
		info.Resource = parts[2]
		info.Name = parts[3]
		if len(parts) > 4 {
			info.SubResource = parts[4]
		}
	} else if len(parts) >= 2 {
		// cluster-scoped资源
		info.Resource = parts[0]
		info.Name = parts[1]
		if len(parts) > 2 {
			info.SubResource = parts[2]
		}
	} else {
		return nil, fmt.Errorf("invalid resource path")
	}

	return info, nil
}

// buildSubResourcePath 构建子资源请求路径
func buildSubResourcePath(apiInfo *APIInfo) string {
	var path string

	if apiInfo.Group == "" {
		path = fmt.Sprintf("/api/%s", apiInfo.Version)
	} else {
		path = fmt.Sprintf("/apis/%s/%s", apiInfo.Group, apiInfo.Version)
	}

	if apiInfo.Namespace != "" {
		path = fmt.Sprintf("%s/namespaces/%s", path, apiInfo.Namespace)
	}

	path = fmt.Sprintf("%s/%s/%s", path, apiInfo.Resource, apiInfo.Name)

	if apiInfo.SubResource != "" {
		path = fmt.Sprintf("%s/%s", path, apiInfo.SubResource)
	}

	return path
}

// sendSubResourceRequest 发送子资源请求
func sendSubResourceRequest(config *rest.Config, apiInfo *APIInfo, path string, method string, data []byte) ([]byte, error) {
	// 复制config并设置GroupVersion
	configCopy := *config
	if apiInfo.Group == "" {
		configCopy.GroupVersion = &schema.GroupVersion{Group: "", Version: apiInfo.Version}
	} else {
		configCopy.GroupVersion = &schema.GroupVersion{Group: apiInfo.Group, Version: apiInfo.Version}
	}
	configCopy.APIPath = "/api"
	if apiInfo.Group != "" {
		configCopy.APIPath = "/apis"
	}
	configCopy.NegotiatedSerializer = serializer.WithoutConversionCodecFactory{CodecFactory: scheme.Codecs}

	client, err := rest.RESTClientFor(&configCopy)
	if err != nil {
		return nil, err
	}

	req := client.Verb(method).AbsPath(path)

	if data != nil {
		// 根据请求方法设置正确的Content-Type
		contentType := "application/json"
		if method == "PATCH" {
			// 使用 Strategic Merge Patch 格式（Kubernetes 默认推荐）
			contentType = "application/strategic-merge-patch+json"
		}
		req = req.Body(data).SetHeader("Content-Type", contentType)
	}

	result := req.Do(context.Background())
	if result.Error() != nil {
		return nil, result.Error()
	}

	return result.Raw()
}

// getK8sConfig 获取Kubernetes配置
func getK8sConfig() (*rest.Config, error) {
	// 1. 优先使用当前目录下的kubeconfig文件
	currentDir, err := os.Getwd()
	if err == nil {
		kubeconfigPath := filepath.Join(currentDir, "kubeconfig")
		if _, err := os.Stat(kubeconfigPath); err == nil {
			config, err := clientcmd.BuildConfigFromFlags("", kubeconfigPath)
			if err == nil {
				log.Printf("Using kubeconfig from current directory: %s\n", kubeconfigPath)
				return config, nil
			}
			log.Printf("Failed to load kubeconfig from current directory: %v\n", err)
		}
	}

	// 2. 尝试使用in-cluster配置
	config, err := rest.InClusterConfig()
	if err == nil {
		log.Println("Using in-cluster config")
		return config, nil
	}

	// 3. 使用默认kubeconfig（~/.kube/config或KUBECONFIG环境变量）
	loadingRules := clientcmd.NewDefaultClientConfigLoadingRules()
	configOverrides := &clientcmd.ConfigOverrides{}
	kubeConfig := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loadingRules, configOverrides)
	log.Println("Using default kubeconfig")
	return kubeConfig.ClientConfig()
}

func main() {
	// 示例使用
	subResourceAPI := "/api/v1/namespaces/default/pods/nginx/status"
	verbs := []string{"GET", "PATCH", "UPDATE"}

	fmt.Printf("Analyzing sub-resource: %s\n", subResourceAPI)
	fmt.Printf("Verbs: %v\n\n", verbs)

	result, err := AnalyzeSubResourceCapability(subResourceAPI, verbs)
	if err != nil {
		log.Fatalf("Analysis failed: %v", err)
	}

	// 输出结果
	output, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		log.Fatalf("Failed to marshal result: %v", err)
	}

	fmt.Println("Analysis Result:")
	fmt.Println(string(output))
}
