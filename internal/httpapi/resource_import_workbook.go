package httpapi

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/xuri/excelize/v2"

	"github.com/calm195/liyuanci-backend-go/internal/modules/resourceplaza"
)

const (
	resourceImportSheet        = "资料导入"
	resourceImportOptionsSheet = "选项"
	resourceImportMaxSheetRow  = 10001
	resourceImportMaxExpanded  = 8 << 20
)

var resourceImportColumns = []string{
	"标题", "资料分类", "简介", "下载链接", "提取码", "课程名称", "课程类型", "任课教师", "资料用途",
}

func resourceImportTemplate(categories []resourceplaza.ResourceImportCategory) ([]byte, error) {
	book := excelize.NewFile()
	defer book.Close()
	if err := book.SetSheetName(book.GetSheetName(0), resourceImportSheet); err != nil {
		return nil, err
	}
	if _, err := book.NewSheet(resourceImportOptionsSheet); err != nil {
		return nil, err
	}

	if err := book.SetSheetRow(resourceImportSheet, "A1", &resourceImportColumns); err != nil {
		return nil, err
	}
	if err := book.SetSheetRow(resourceImportOptionsSheet, "A1", &[]string{"启用分类", "分类类型", "", "资料用途", "课程类型", "", "填表说明"}); err != nil {
		return nil, err
	}
	if err := styleResourceImportTemplate(book); err != nil {
		return nil, err
	}
	if err := writeResourceImportOptions(book, categories); err != nil {
		return nil, err
	}
	data, err := book.WriteToBuffer()
	if err != nil {
		return nil, err
	}
	return data.Bytes(), nil
}

func styleResourceImportTemplate(book *excelize.File) error {
	widths := []float64{30, 18, 35, 42, 13, 23, 18, 19, 17}
	for index, width := range widths {
		column, err := excelize.ColumnNumberToName(index + 1)
		if err != nil {
			return err
		}
		if err := book.SetColWidth(resourceImportSheet, column, column, width); err != nil {
			return err
		}
	}
	if err := book.SetColWidth(resourceImportOptionsSheet, "A", "E", 20); err != nil {
		return err
	}
	if err := book.SetColWidth(resourceImportOptionsSheet, "G", "G", 80); err != nil {
		return err
	}
	textFormat, err := book.NewStyle(&excelize.Style{NumFmt: 49})
	if err != nil {
		return err
	}
	if err := book.SetColStyle(resourceImportSheet, "A:I", textFormat); err != nil {
		return err
	}
	heading, err := book.NewStyle(&excelize.Style{
		Font:      &excelize.Font{Bold: true, Color: "FFFFFF"},
		Fill:      excelize.Fill{Type: "pattern", Color: []string{"233B50"}, Pattern: 1},
		Alignment: &excelize.Alignment{Vertical: "center"},
	})
	if err != nil {
		return err
	}
	if err := book.SetCellStyle(resourceImportSheet, "A1", "I1", heading); err != nil {
		return err
	}
	if err := book.SetCellStyle(resourceImportOptionsSheet, "A1", "G1", heading); err != nil {
		return err
	}
	if err := book.SetRowHeight(resourceImportSheet, 1, 24); err != nil {
		return err
	}
	return book.SetPanes(resourceImportSheet, &excelize.Panes{Freeze: true, YSplit: 1, TopLeftCell: "A2", ActivePane: "bottomLeft"})
}

func writeResourceImportOptions(book *excelize.File, categories []resourceplaza.ResourceImportCategory) error {
	for index, category := range categories {
		kind := "普通资料"
		if category.IsCourse {
			kind = "课程专用"
		}
		row := []string{category.Name, kind}
		if err := book.SetSheetRow(resourceImportOptionsSheet, fmt.Sprintf("A%d", index+2), &row); err != nil {
			return err
		}
	}
	if err := addResourceImportOptions(book, "B", "A", "ResourceCategories", len(categories), false); err != nil {
		return err
	}
	for _, options := range []struct {
		target, source, name string
		values               []string
	}{
		{"G", "E", "ResourceCourseTypes", resourceplaza.ResourceImportCourseTypeLabels()},
		{"I", "D", "ResourceMaterialKinds", resourceplaza.ResourceImportKindLabels()},
	} {
		if err := book.SetSheetCol(resourceImportOptionsSheet, options.source+"2", &options.values); err != nil {
			return err
		}
		if err := addResourceImportOptions(book, options.target, options.source, options.name, len(options.values), true); err != nil {
			return err
		}
	}
	guide := []string{
		fmt.Sprintf("在「资料导入」填写，一行一份，保留第一行表头。每批最多 %d 行。", resourceplaza.ResourceImportMaxRows),
		"标题、资料分类和下载链接必填。下载链接使用 HTTP 或 HTTPS。",
		"普通资料可以手填新分类，课程相关四列留空。",
		"课程资料使用课程专用分类，填写课程名称及资料用途。",
		"新建课程须提供课程类型，也可以在预检时补选。",
		"任课教师留空表示课程通用。指定教师须已有有效开课。",
		"提取码按文本保存，可保留前导零。",
	}
	return book.SetSheetCol(resourceImportOptionsSheet, "G2", &guide)
}

func addResourceImportOptions(book *excelize.File, target, source, name string, count int, strict bool) error {
	if count == 0 {
		return nil
	}
	ref := fmt.Sprintf("'%s'!$%s$2:$%s$%d", resourceImportOptionsSheet, source, source, count+1)
	if err := book.SetDefinedName(&excelize.DefinedName{Name: name, RefersTo: ref}); err != nil {
		return err
	}
	dropdown := excelize.NewDataValidation(true)
	dropdown.SetSqref(fmt.Sprintf("%s2:%s%d", target, target, resourceplaza.ResourceImportMaxRows+1))
	dropdown.SetSqrefDropList(name)
	if strict {
		dropdown.SetError(excelize.DataValidationErrorStyleStop, "请选择已有选项", "请从下拉菜单中选择。")
	}
	return book.AddDataValidation(resourceImportSheet, dropdown)
}

func parseResourceImportWorkbook(source []byte) ([]resourceplaza.ResourceImportRow, error) {
	book, err := excelize.OpenReader(bytes.NewReader(source), excelize.Options{
		UnzipSizeLimit: resourceImportMaxExpanded, UnzipXMLSizeLimit: resourceImportMaxExpanded,
	})
	if err != nil {
		return nil, errors.New("无法读取工作簿，请上传有效的 .xlsx 文件")
	}
	defer book.Close()
	sheet := resourceImportSheet
	if !slices.Contains(book.GetSheetList(), sheet) {
		sheet = book.GetSheetName(0)
	}
	iterator, err := book.Rows(sheet)
	if err != nil {
		return nil, errors.New("找不到资料导入工作表")
	}
	defer iterator.Close()
	rows := make([]resourceplaza.ResourceImportRow, 0)
	for line := 1; iterator.Next(); line++ {
		if line > resourceImportMaxSheetRow {
			return nil, errors.New("工作表有效区域过大，请删除末尾多余的行")
		}
		cells, err := iterator.Columns()
		if err != nil {
			return nil, fmt.Errorf("无法读取第 %d 行", line)
		}
		if line == 1 {
			if !slices.Equal(cells, resourceImportColumns) {
				return nil, errors.New("请保留下载模板中的九列表头和列顺序")
			}
			if err := checkResourceImportCells(book, sheet, line, cells); err != nil {
				return nil, err
			}
			continue
		}
		if len(cells) == 0 {
			continue
		}
		if len(cells) > len(resourceImportColumns) {
			return nil, fmt.Errorf("第 %d 行包含模板范围以外的数据", line)
		}
		if err := checkResourceImportCells(book, sheet, line, cells); err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(cells, func(cell string) bool { return strings.TrimSpace(cell) != "" }) {
			continue
		}
		if len(rows) >= resourceplaza.ResourceImportMaxRows {
			return nil, fmt.Errorf("每批最多导入 %d 份资料", resourceplaza.ResourceImportMaxRows)
		}
		var values [9]string
		copy(values[:], cells)
		rows = append(rows, resourceplaza.ResourceImportRow{
			RowNumber: line, Title: values[0], Category: values[1], Description: values[2],
			DownloadURL: values[3], ExtractionCode: values[4], Course: values[5], CourseType: values[6],
			Teacher: values[7], Kind: values[8],
		})
	}
	if iterator.Error() != nil {
		return nil, errors.New("无法读完整张资料导入表")
	}
	if len(rows) == 0 {
		return nil, errors.New("请至少填写一份资料")
	}
	return rows, nil
}

func checkResourceImportCells(book *excelize.File, sheet string, line int, cells []string) error {
	for column := range cells {
		address, err := excelize.CoordinatesToCellName(column+1, line)
		if err != nil {
			return fmt.Errorf("第 %d 行包含无法读取的单元格", line)
		}
		cellType, err := book.GetCellType(sheet, address)
		if err != nil || cellType == excelize.CellTypeError {
			return fmt.Errorf("第 %d 行%s包含无法读取的单元格", line, resourceImportColumns[column])
		}
		formula, err := book.GetCellFormula(sheet, address)
		if err != nil || formula != "" {
			return fmt.Errorf("第 %d 行%s请填写文本值", line, resourceImportColumns[column])
		}
	}
	return nil
}
