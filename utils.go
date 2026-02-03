package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gopkg.in/yaml.v2"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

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

// isArrayIndexUtil 判断字段名是否为数组索引格式 [0], [1] 等
func isArrayIndexUtil(field string) bool {
	return strings.HasPrefix(field, "[") && strings.HasSuffix(field, "]")
}

// parseArrayIndexUtil 解析数组索引，例如 "[0]" -> 0
func parseArrayIndexUtil(field string) (int, error) {
	if !isArrayIndexUtil(field) {
		return -1, fmt.Errorf("not an array index: %s", field)
	}
	indexStr := field[1 : len(field)-1]
	return strconv.Atoi(indexStr)
}

// getNestedField 获取嵌套字段值
func getNestedField(obj map[string]interface{}, fieldPath []string) interface{} {
	if len(fieldPath) == 0 {
		return nil
	}

	if len(fieldPath) == 1 {
		field := fieldPath[0]
		// 第一层不应该是数组索引
		if isArrayIndexUtil(field) {
			return nil
		}
		return obj[field]
	}

	field := fieldPath[0]

	// 第一层不应该是数组索引
	if isArrayIndexUtil(field) {
		return nil
	}

	value, ok := obj[field]
	if !ok {
		return nil
	}

	// 检查下一层是否为数组索引
	if len(fieldPath) > 1 && isArrayIndexUtil(fieldPath[1]) {
		// 当前字段应该是数组
		if arr, ok := value.([]interface{}); ok {
			index, err := parseArrayIndexUtil(fieldPath[1])
			if err != nil || index < 0 || index >= len(arr) {
				return nil
			}

			// 如果只剩数组索引，直接返回数组元素
			if len(fieldPath) == 2 {
				return arr[index]
			}

			// 继续递归处理数组元素内的字段
			if elemMap, ok := arr[index].(map[string]interface{}); ok {
				return getNestedField(elemMap, fieldPath[2:])
			}
			return nil
		}
		return nil
	}

	// 普通嵌套对象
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
			// if strings.HasSuffix(exp, "5") {
			// 	return strings.HasSuffix(act, "5") || act == exp
			// }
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

// removeResourceVersion 去除对象中的metadata.resourceVersion字段
func removeResourceVersion(obj interface{}) interface{} {
	if obj == nil {
		return obj
	}

	objMap, ok := obj.(map[string]interface{})
	if !ok {
		return obj
	}

	// 深拷贝对象
	result := make(map[string]interface{})
	for k, v := range objMap {
		result[k] = v
	}

	// 去除metadata.resourceVersion
	if metadata, ok := result["metadata"].(map[string]interface{}); ok {
		// 创建metadata的副本
		newMetadata := make(map[string]interface{})
		for k, v := range metadata {
			if k != "resourceVersion" {
				newMetadata[k] = v
			}
		}
		result["metadata"] = newMetadata
	}

	return result
}

// loadConfig 从YAML文件加载配置
func loadConfig(configPath string) (*Config, error) {
	data, err := os.ReadFile(configPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}

	var config Config
	if err := yaml.Unmarshal(data, &config); err != nil {
		return nil, fmt.Errorf("failed to parse config file: %w", err)
	}

	return &config, nil
}

// createOutputWriter 创建输出写入器
func createOutputWriter(config *Config) (*os.File, error) {
	if config.Output.Mode == "file" {
		if config.Output.FilePath == "" {
			return nil, fmt.Errorf("output file path is required when mode is 'file'")
		}
		file, err := os.Create(config.Output.FilePath)
		if err != nil {
			return nil, fmt.Errorf("failed to create output file: %w", err)
		}
		return file, nil
	}
	return nil, nil // stdout模式不需要文件
}

// writeOutput 写入输出
func writeOutput(config *Config, writer *os.File, content string) error {
	if config.Output.Mode == "file" {
		if writer == nil {
			return fmt.Errorf("file writer is nil")
		}
		_, err := writer.WriteString(content)
		return err
	}
	// stdout模式
	fmt.Print(content)
	return nil
}

// simplifyFieldPath 简化字段路径，移除数组索引及其之后的部分
// 例如: "status.conditions.[0].status" -> "status.conditions"
func simplifyFieldPath(fieldPath string) string {
	// 查找第一个数组索引的位置
	idx := strings.Index(fieldPath, ".[")
	if idx == -1 {
		return fieldPath
	}
	// 返回数组索引之前的部分
	return fieldPath[:idx]
}

// simplifyFields 对字段列表进行简化和去重
func simplifyFields(fields []string) []string {
	if len(fields) == 0 {
		return fields
	}

	// 使用map进行去重
	seen := make(map[string]bool)
	var result []string

	for _, field := range fields {
		simplified := simplifyFieldPath(field)
		if !seen[simplified] {
			seen[simplified] = true
			result = append(result, simplified)
		}
	}

	return result
}
