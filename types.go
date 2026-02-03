package main

// Config 配置文件结构
type Config struct {
	Output       OutputConfig        `yaml:"output"`
	SubResources []SubResourceConfig `yaml:"subResources"`
}

// OutputConfig 输出配置
type OutputConfig struct {
	Mode     string `yaml:"mode"`     // stdout 或 file
	FilePath string `yaml:"filePath"` // 当mode为file时使用
}

// SubResourceConfig 子资源配置
type SubResourceConfig struct {
	API   string   `yaml:"api"`
	Verbs []string `yaml:"verbs"`
}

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
