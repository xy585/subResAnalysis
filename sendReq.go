package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/client-go/rest"
	"k8s.io/kubectl/pkg/scheme"
)

// sendSubResourceRequest 发送子资源请求
func sendSubResourceRequest(config *rest.Config, apiInfo *APIInfo, path string, method string, data []byte) ([]byte, error) {
	if method == "UPDATE" {
		method = "PUT"
	}
	if method == "CREATE" {
		method = "POST"
	}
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

// isArrayIndex 判断字段名是否为数组索引格式 [0], [1] 等
func isArrayIndex(field string) bool {
	return strings.HasPrefix(field, "[") && strings.HasSuffix(field, "]")
}

// parseArrayIndex 解析数组索引，例如 "[0]" -> 0
func parseArrayIndex(field string) (int, error) {
	if !isArrayIndex(field) {
		return -1, fmt.Errorf("not an array index: %s", field)
	}
	indexStr := field[1 : len(field)-1]
	return strconv.Atoi(indexStr)
}

// buildUpdateData 构造UPDATE请求数据
func buildUpdateData(fieldPath []string, newValue interface{}) ([]byte, error) {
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
	//patch := make(map[string]interface{})
	data, err := json.Marshal(originalObject)
	if err != nil {
		return nil, err
	}

	var obj map[string]interface{}
	if err := json.Unmarshal(data, &obj); err != nil {
		return nil, err
	}
	buildNestedPatch(obj, fieldPath, newValue)
	return json.Marshal(obj)
}

// buildNestedPatch 递归构建嵌套的patch对象
func buildNestedPatch(obj map[string]interface{}, fieldPath []string, value interface{}) {
	if len(fieldPath) == 0 {
		return
	}

	if len(fieldPath) == 1 {
		field := fieldPath[0]
		// 如果是数组索引，不应该出现在这里（应该在上层处理）
		if !isArrayIndex(field) {
			obj[field] = value
		}
		return
	}

	field := fieldPath[0]

	// 检查是否为数组索引
	if isArrayIndex(field) {
		// 数组索引不能直接作为map的key，这种情况需要特殊处理
		// 在Strategic Merge Patch中，通常不直接修改数组元素
		return
	}

	// 创建嵌套对象
	if _, ok := obj[field]; !ok {
		obj[field] = make(map[string]interface{})
	}

	if nested, ok := obj[field].(map[string]interface{}); ok {
		buildNestedPatch(nested, fieldPath[1:], value)
	} else if arr, ok := obj[field].([]interface{}); ok {
		// 如果下一个是数组索引
		if len(fieldPath) > 1 && isArrayIndex(fieldPath[1]) {
			index, err := parseArrayIndex(fieldPath[1])
			if err == nil && index >= 0 && index < len(arr) {
				// 处理数组元素
				if len(fieldPath) == 2 {
					arr[index] = value
				} else if elemMap, ok := arr[index].(map[string]interface{}); ok {
					buildNestedPatch(elemMap, fieldPath[2:], value)
				}
			}
		}
	}
}

// setNestedField 设置嵌套字段值
func setNestedField(obj map[string]interface{}, fieldPath []string, value interface{}) {
	if len(fieldPath) == 0 {
		return
	}

	if len(fieldPath) == 1 {
		field := fieldPath[0]
		// 如果是数组索引，不应该出现在这里
		if !isArrayIndex(field) {
			obj[field] = value
		}
		return
	}

	field := fieldPath[0]

	// 检查是否为数组索引（第一层不应该是数组索引）
	if isArrayIndex(field) {
		return
	}

	// 确保字段存在
	if _, ok := obj[field]; !ok {
		obj[field] = make(map[string]interface{})
	}

	// 递归处理
	if nested, ok := obj[field].(map[string]interface{}); ok {
		setNestedField(nested, fieldPath[1:], value)
	} else if arr, ok := obj[field].([]interface{}); ok {
		// 处理数组类型
		if len(fieldPath) > 1 && isArrayIndex(fieldPath[1]) {
			index, err := parseArrayIndex(fieldPath[1])
			if err == nil && index >= 0 && index < len(arr) {
				// 如果只剩数组索引，直接设置值
				if len(fieldPath) == 2 {
					arr[index] = value
				} else {
					// 继续递归处理数组元素内部的字段
					if elemMap, ok := arr[index].(map[string]interface{}); ok {
						setNestedField(elemMap, fieldPath[2:], value)
					}
				}
			}
		}
	}
}
