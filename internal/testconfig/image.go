package testconfig

// ImageUploadFixture 保持合成图片的像素和格式，并补齐上传流程所需的字节数。
func ImageUploadFixture(data []byte) []byte {
	if len(data) > 2*1024 {
		return data
	}
	fixture := make([]byte, 2*1024+1)
	copy(fixture, data)
	return fixture
}
