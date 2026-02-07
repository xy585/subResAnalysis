package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/gertd/go-pluralize"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
)

var originalObject interface{}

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
	originalObject = removeResourceVersion(rawObject.Object)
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
		case "CREATE":
			fields, err := analyzeCreateCapability(config, apiInfo, rawObject)
			if err != nil {
				log.Printf("failed to analyze CREATE capability: %v", err)
				continue
			}
			cap.Capabilities[verb] = fields
		}
	}

	// 对所有结果进行简化处理
	for verb := range cap.Capabilities {
		cap.Capabilities[verb] = simplifyFields(cap.Capabilities[verb])
	}
	resetObj, err := json.Marshal(originalObject)
	if err == nil {
		sendSubResourceRequest(config, apiInfo, buildSubResourcePath(apiInfo), "UPDATE", resetObj)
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
	fields := extractTopLevelFields(result, apiInfo.Resource)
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

func analyzeCreateCapability(config *rest.Config, apiInfo *APIInfo, rawObject *unstructured.Unstructured) ([]string, error) {
	fields := []string{}
	data := rawObject.Object

	// DFS分析
	dfsAnalyze(config, apiInfo, data, []string{}, "CREATE", &fields)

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
				if testFieldModification(config, apiInfo, newPath, getStringData(field, v), verb) {
					*result = append(*result, strings.Join(newPath, "."))
				}
			case int, int64, float64:
				if testFieldModification(config, apiInfo, newPath, 727, verb) {
					*result = append(*result, strings.Join(newPath, "."))
				}
			case bool:
				if testFieldModification(config, apiInfo, newPath, !v, verb) {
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
func testFieldModification(config *rest.Config, apiInfo *APIInfo, fieldPath []string, newValue interface{}, verb string) bool {
	var reqData []byte
	var err error

	path := buildSubResourcePath(apiInfo)

	if verb == "UPDATE" || verb == "CREATE" {
		reqData, err = buildUpdateData(fieldPath, newValue)

	} else if verb == "PATCH" {
		reqData, err = buildPatchData(fieldPath, newValue)
	}

	if err != nil {
		fmt.Println("Error building request data:", err)
		return false
	}

	// 发送请求
	respData, err := sendSubResourceRequest(config, apiInfo, path, verb, reqData)
	if err != nil {
		//fmt.Println("Error sending request:", err)
		return false
	}

	// 解析响应，检查字段是否真的被修改
	var respObj map[string]interface{}
	if err := json.Unmarshal(respData, &respObj); err != nil {
		fmt.Println("Error unmarshaling response:", err)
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

// extractTopLevelFields 提取一级字段
func extractTopLevelFields(data []byte, resource string) []string {
	var obj map[string]interface{}
	if err := json.Unmarshal(data, &obj); err != nil {
		return []string{}
	}
	pluralize := pluralize.NewClient()
	fields := []string{}
	for field := range obj {
		if field == "kind" {
			if pluralize.Plural(strings.ToLower(obj[field].(string))) != resource {
				return []string{obj[field].(string)}
			}
		}
		fields = append(fields, field)
	}
	return fields
}

func main() {
	// 从配置文件读取
	configPath := "config.yaml" //config.yaml
	if len(os.Args) > 1 {
		configPath = os.Args[1]
	}

	config, err := loadConfig(configPath)
	if err != nil {
		log.Fatalf("Failed to load config: %v", err)
	}

	// 设置默认输出模式
	if config.Output.Mode == "" {
		config.Output.Mode = "stdout"
	}

	// 创建输出写入器
	outputWriter, err := createOutputWriter(config)
	if err != nil {
		log.Fatalf("Failed to create output writer: %v", err)
	}
	if outputWriter != nil {
		defer outputWriter.Close()
		fmt.Printf("Output will be written to file: %s\n\n", config.Output.FilePath)
	}

	fmt.Printf("Loaded %d sub-resource(s) from config\n\n", len(config.SubResources))

	// 收集所有结果
	var allResults []SubResourceCapability

	// 分析每个子资源
	for i, subRes := range config.SubResources {
		fmt.Printf("[%d/%d] Analyzing sub-resource: %s\n", i+1, len(config.SubResources), subRes.API)
		fmt.Printf("Verbs: %v\n", subRes.Verbs)

		result, err := AnalyzeSubResourceCapability(subRes.API, subRes.Verbs)
		if err != nil {
			log.Printf("Analysis failed for %s: %v\n\n", subRes.API, err)
			continue
		}

		allResults = append(allResults, *result)
		//fmt.Printf("✓ Completed\n\n")
		//time.Sleep(10000 * time.Millisecond)
	}

	// 格式化所有结果
	var output []byte
	if len(allResults) == 1 {
		output, err = json.MarshalIndent(allResults[0], "", "  ")
	} else {
		output, err = json.MarshalIndent(allResults, "", "  ")
	}
	if err != nil {
		log.Fatalf("Failed to marshal results: %v", err)
	}

	// 写入输出
	if config.Output.Mode == "stdout" {
		fmt.Println("Analysis Results:")
		fmt.Println("=", strings.Repeat("=", 50))
	}

	if err := writeOutput(config, outputWriter, string(output)+"\n"); err != nil {
		log.Fatalf("Failed to write output: %v", err)
	}

	if config.Output.Mode == "file" {
		fmt.Printf("\n✓ Results successfully written to: %s\n", config.Output.FilePath)
	}
}

func getStringData(fieldName string, originValue string) string {
	if strings.Contains(strings.ToLower(fieldName), "ip") {
		return "1.1.1.1"
	}
	if strings.Contains(strings.ToLower(fieldName), "time") {
		return "2021-02-03T10:56:18Z"
	}
	return originValue + "5"
}
