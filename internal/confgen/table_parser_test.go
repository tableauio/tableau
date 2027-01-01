package confgen

import (
	"context"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tableauio/tableau/format"
	"github.com/tableauio/tableau/internal/importer/book"
	"github.com/tableauio/tableau/internal/x/xerrors"
	"github.com/tableauio/tableau/proto/tableaupb"
	"github.com/tableauio/tableau/proto/tableaupb/internalpb"
	"github.com/tableauio/tableau/proto/tableaupb/unittestpb"
	"google.golang.org/protobuf/proto"
)

func newTableParserForTest() *sheetParser {
	return NewExtendedSheetParser(context.Background(), "protoconf", "Asia/Shanghai",
		book.MetabookOptions(),
		book.MetasheetOptions(context.Background()),
		&SheetParserExtInfo{
			InputDir:       "",
			SubdirRewrites: map[string]string{},
			BookFormat:     format.CSV,
		}, SourceLocation{})
}

func TestTableParser_parseTableMetasheet(t *testing.T) {
	type args struct {
		sheet *book.Sheet
	}
	tests := []struct {
		name    string
		parser  *sheetParser
		args    args
		wantErr bool
		err     error
	}{
		{
			name:   "E2013: invalid syntax of boolean value",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"@TABLEAU",
					[][]string{
						{"Sheet", "OrderedMap", "Mode"},
						{"Enum", "MODE_ENUM_TYPE", ""},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE2013,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.parser.Parse(&internalpb.Metasheet{}, tt.args.sheet)
			if (err != nil) != tt.wantErr {
				t.Errorf("sheetParser.Parse() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil {
				// t.Logf("err: %v", xerrors.Inspect(err))
				require.Equal(t, xerrors.ModuleConf, xerrors.Inspect(err).GetValue(xerrors.KeyModule))
				require.ErrorIs(t, err, tt.err)
			}
		})
	}
}

func TestTableParser_parseVerticalMapWithDuplicateKey(t *testing.T) {
	type args struct {
		sheet *book.Sheet
	}
	tests := []struct {
		name    string
		parser  *sheetParser
		args    args
		wantErr bool
		err     error
	}{
		{
			name:   "no duplicate key",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"MallConf",
					[][]string{
						{"ShopID", "GoodsID", "Price"},
						{"1", "1", "10"},
						{"2", "2", "20"},
						{"3", "3", "30"},
					}),
			},
			wantErr: false,
		},
		{
			name:   "duplicate shop",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"MallConf",
					[][]string{
						{"ShopID", "GoodsID", "Price"},
						{"1", "1", "10"},
						{"1", "2", "20"},
						{"1", "3", "30"},
					}),
			},
			wantErr: false,
		},
		{
			name:   "duplicate goods",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"MallConf",
					[][]string{
						{"ShopID", "GoodsID", "Price"},
						{"1", "1", "10"},
						{"2", "1", "20"},
						{"3", "1", "30"},
					}),
			},
			wantErr: false,
		},
		{
			name:   "duplicate shop and goods",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"MallConf",
					[][]string{
						{"ShopID", "GoodsID", "Price"},
						{"1", "1", "10"},
						{"1", "1", "20"},
						{"1", "1", "30"},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE2005,
		},
		{
			name:   "duplicate col name",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"MallConf",
					[][]string{
						{"ShopID", "GoodsID", "GoodsID", "Price"},
						{"1", "1", "1", "10"},
						{"2", "2", "2", "20"},
						{"3", "3", "3", "30"},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE0003,
		},
		{
			name:   "duplicate empty col name",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"MallConf",
					[][]string{
						{"ShopID", "", "GoodsID", "", "Price"},
						{"1", "x", "1", "x", "10"},
						{"2", "x", "2", "x", "20"},
						{"3", "x", "3", "x", "30"},
					}),
			},
			wantErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.parser.Parse(&unittestpb.MallConf{}, tt.args.sheet)
			if (err != nil) != tt.wantErr {
				t.Errorf("sheetParser.Parse() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil {
				require.ErrorIs(t, err, tt.err)
			}
		})
	}
}

func TestTableParser_verticalMapKeyOrder(t *testing.T) {
	for _, tt := range []struct {
		name     string
		order    tableaupb.Order
		keys     []string
		wantCell string
	}{
		{"no order", tableaupb.Order_ORDER_NONE, []string{"2", "1"}, ""},
		{"numeric order", tableaupb.Order_ORDER_ASC, []string{"2", "10"}, ""},
		{"ascending violation", tableaupb.Order_ORDER_ASC, []string{"2", "1"}, "A3"},
		{"descending violation", tableaupb.Order_ORDER_DESC, []string{"1", "2"}, "A3"},
		{"adjacent rows merge", tableaupb.Order_ORDER_ASC, []string{"1", "1"}, ""},
		{"strict order", tableaupb.Order_ORDER_STRICTLY_ASC, []string{"1", "1"}, "A3"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := newTableParserForTest()
			shop := (&unittestpb.MallConf_Shop{}).ProtoReflect().Descriptor()
			key := p.parseFieldDescriptor(shop.Fields().ByName("shop_id"))
			key.opts.Prop = &tableaupb.FieldProp{Order: tt.order}

			rows := [][]string{{"ShopID", "GoodsID", "Price"}}
			for i, id := range tt.keys {
				rows = append(rows, []string{id, strconv.Itoa(i + 1), "10"})
			}
			err := p.Parse(&unittestpb.MallConf{}, book.NewTableSheet("MallConf", rows))
			if tt.wantCell == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, xerrors.ErrE2026)
			require.Equal(t, tt.wantCell, xerrors.Inspect(err).GetValue(xerrors.KeyDataCellPos))
		})
	}
}

func TestTableParser_rejectsOutOfOrderMerge(t *testing.T) {
	p := newTableParserForTest()
	shop := (&unittestpb.MallConf_Shop{}).ProtoReflect().Descriptor()
	key := p.parseFieldDescriptor(shop.Fields().ByName("shop_id"))
	key.opts.Prop = &tableaupb.FieldProp{Order: tableaupb.Order_ORDER_ASC}

	sheet := book.NewTableSheet("MallConf", [][]string{
		{"ShopID", "GoodsID", "Price"},
		{"1", "10", "5"},
		{"2", "20", "6"},
		{"1", "99", "7"},
	})
	msg := &unittestpb.MallConf{}
	err := p.Parse(msg, sheet)
	require.ErrorIs(t, err, xerrors.ErrE2026)
	require.Equal(t, "A4", xerrors.Inspect(err).GetValue(xerrors.KeyDataCellPos))
	require.Contains(t, msg.ShopMap, uint32(1))
	require.Contains(t, msg.ShopMap[1].GoodsMap, uint32(10))
	require.NotContains(t, msg.ShopMap[1].GoodsMap, uint32(99))
}

func TestTableParser_horizontalMapKeyOrder(t *testing.T) {
	for _, tt := range []struct {
		name      string
		aggregate bool
		nextRow   []string
		wantCell  string
	}{
		{"same map repeated", false, []string{"1", "3", "10", "4", "20"}, ""},
		{"out of order in row", false, []string{"2", "2", "10", "1", "20"}, "D3"},
		{"new parent", true, []string{"2", "1", "10", "2", "20"}, ""},
		{"out of order across rows", true, []string{"1", "1", "10", "2", "20"}, "B3"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := newTableParserForTest()
			hero := (&unittestpb.HorizontalAggregateMap_Hero{}).ProtoReflect().Descriptor()
			items := p.parseFieldDescriptor(hero.Fields().ByName("item_map"))
			items.opts.Prop.Aggregate = tt.aggregate
			key := p.parseFieldDescriptor(items.fd.MapValue().Message().Fields().ByName("id"))
			key.opts.Prop = &tableaupb.FieldProp{Order: tableaupb.Order_ORDER_ASC}

			sheet := book.NewTableSheet("HorizontalAggregateMap", [][]string{
				{"HeroID", "Item1ID", "Item1Num", "Item2ID", "Item2Num"},
				{"1", "3", "10", "4", "20"},
				tt.nextRow,
			})
			err := p.Parse(&unittestpb.HorizontalAggregateMap{}, sheet)
			if tt.wantCell == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, xerrors.ErrE2026)
			require.Equal(t, tt.wantCell, xerrors.Inspect(err).GetValue(xerrors.KeyDataCellPos))
		})
	}
}

func TestTableParser_verticalKeyedListOrder(t *testing.T) {
	p := newTableParserForTest()
	item := (&unittestpb.SequenceKeyInVerticalKeyedList_Item{}).ProtoReflect().Descriptor()
	key := p.parseFieldDescriptor(item.Fields().ByName("id"))
	key.opts.Prop.Order = tableaupb.Order_ORDER_STRICTLY_ASC

	sheet := book.NewTableSheet("SequenceKeyInVerticalKeyedList", [][]string{
		{"ID", "PropID", "PropName"},
		{"1", "1", "attack"},
		{"1", "2", "defence"},
	})
	msg := &unittestpb.SequenceKeyInVerticalKeyedList{}
	err := p.Parse(msg, sheet)
	require.ErrorIs(t, err, xerrors.ErrE2026)
	require.Equal(t, "A3", xerrors.Inspect(err).GetValue(xerrors.KeyDataCellPos))
	require.Len(t, msg.ItemList, 1)
	require.Contains(t, msg.ItemList[0].PropMap, int32(1))
	require.NotContains(t, msg.ItemList[0].PropMap, int32(2))
}

func TestTableParser_parseVerticalMapWithEmptyKey(t *testing.T) {
	type args struct {
		sheet *book.Sheet
	}
	tests := []struct {
		name    string
		parser  *sheetParser
		args    args
		wantErr bool
		err     error
	}{
		{
			name:   "no empty key",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"MallConf",
					[][]string{
						{"ShopID", "GoodsID", "Price"},
						{"1", "1", "10"},
						{"2", "2", "20"},
						{"3", "3", "30"},
					}),
			},
			wantErr: false,
		},
		{
			name:   "one empty key",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"MallConf",
					[][]string{
						{"ShopID", "GoodsID", "Price"},
						{"", "1", "10"},
						{"2", "2", "20"},
						{"3", "3", "30"},
					}),
			},
			wantErr: false,
		},
		{
			name:   "multiple empty keys",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"MallConf",
					[][]string{
						{"ShopID", "GoodsID", "Price"},
						{"", "1", "10"},
						{"", "2", "20"},
						{"3", "3", "30"},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE2017,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.parser.Parse(&unittestpb.MallConf{}, tt.args.sheet)
			if (err != nil) != tt.wantErr {
				t.Errorf("sheetParser.Parse() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil {
				require.ErrorIs(t, err, tt.err)
			}
		})
	}
}

func TestTableParser_parseVerticalMapWithEmptyRow(t *testing.T) {
	type args struct {
		sheet *book.Sheet
	}
	tests := []struct {
		name    string
		parser  *sheetParser
		args    args
		wantErr bool
		err     error
	}{
		{
			name:   "no empty row",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"MallConf",
					[][]string{
						{"ShopID", "GoodsID", "Price"},
						{"1", "1", "10"},
						{"2", "2", "20"},
						{"3", "3", "30"},
					}),
			},
			wantErr: false,
		},
		{
			name:   "one empty row",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"MallConf",
					[][]string{
						{"ShopID", "GoodsID", "Price"},
						{"", "", ""},
						{"2", "2", "20"},
						{"3", "3", "30"},
					}),
			},
			wantErr: false,
		},
		{
			name:   "multiple empty rows",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"MallConf",
					[][]string{
						{"ShopID", "GoodsID", "Price"},
						{"", "", ""},
						{"", "", ""},
						{"3", "3", "30"},
					}),
			},
			wantErr: false,
		},
		{
			name:   "empty key with empty row",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"MallConf",
					[][]string{
						{"ShopID", "GoodsID", "Price"},
						{"", "1", "10"},
						{"", "", ""},
						{"", "", ""},
					}),
			},
			wantErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.parser.Parse(&unittestpb.MallConf{}, tt.args.sheet)
			if (err != nil) != tt.wantErr {
				t.Errorf("sheetParser.Parse() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil {
				require.ErrorIs(t, err, tt.err)
			}
		})
	}
}

func TestTableParser_parseHorizontalMapWithDuplicateKey(t *testing.T) {
	type args struct {
		sheet *book.Sheet
	}
	tests := []struct {
		name    string
		parser  *sheetParser
		args    args
		wantErr bool
		err     error
	}{
		{
			name:   "no duplicate key",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"RewardConf",
					[][]string{
						{"RewardID", "Item1ID", "Item1Num", "Item2ID", "Item2Num"},
						{"1", "1", "10", "2", "20"},
						{"2", "1", "10", "2", "20"},
					}),
			},
			wantErr: false,
		},
		{
			name:   "duplicate item",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"RewardConf",
					[][]string{
						{"RewardID", "Item1ID", "Item1Num", "Item2ID", "Item2Num"},
						{"1", "1", "10", "1", "20"},
						{"2", "1", "10", "2", "20"},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE2005,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.parser.Parse(&unittestpb.RewardConf{}, tt.args.sheet)
			if (err != nil) != tt.wantErr {
				t.Errorf("sheetParser.Parse() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil {
				require.ErrorIs(t, err, tt.err)
			}
		})
	}
}

func TestTableParser_parseHorizontalMapWithEmptyKey(t *testing.T) {
	type args struct {
		sheet *book.Sheet
	}
	tests := []struct {
		name    string
		parser  *sheetParser
		args    args
		wantErr bool
		err     error
	}{
		{
			name:   "no empty key",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"RewardConf",
					[][]string{
						{"RewardID", "Item1ID", "Item1Num", "Item2ID", "Item2Num"},
						{"1", "1", "10", "2", "20"},
						{"2", "1", "10", "2", "20"},
					}),
			},
			wantErr: false,
		},
		{
			name:   "one empty key",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"RewardConf",
					[][]string{
						{"RewardID", "Item1ID", "Item1Num", "Item2ID", "Item2Num"},
						{"1", "1", "10", "", "20"},
						{"2", "1", "10", "2", "20"},
					}),
			},
			wantErr: false,
		},
		{
			name:   "multiple empty keys",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"RewardConf",
					[][]string{
						{"RewardID", "Item1ID", "Item1Num", "Item2ID", "Item2Num", "Item3ID", "Item3Num"},
						{"1", "1", "10", "", "20", "", "30"},
						{"2", "1", "10", "2", "20", "3", "30"},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE2017,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.parser.Parse(&unittestpb.RewardConf{}, tt.args.sheet)
			if (err != nil) != tt.wantErr {
				t.Errorf("sheetParser.Parse() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil {
				require.ErrorIs(t, err, tt.err)
			}
		})
	}
}

func TestTableParser_parseHorizontalMapWithNoDigitSuffix(t *testing.T) {
	parser := newTableParserForTest()
	sheet := book.NewTableSheet(
		"RewardConf",
		[][]string{
			// "ItemID"/"ItemNum" share the "Item" prefix but lack the digit
			// suffix that a horizontal map field requires.
			{"RewardID", "ItemID", "ItemNum"},
			{"1", "100", "200"},
		})
	err := parser.Parse(&unittestpb.RewardConf{}, sheet)
	require.Error(t, err)
	// Error code: E2029 (no cell with digit suffix for horizontal map field).
	require.ErrorIs(t, err, xerrors.ErrE2029)

	serr := xerrors.Inspect(err)
	require.Equal(t, xerrors.ModuleConf, serr.GetValue(xerrors.KeyModule))
	// Semantic details from the ecode.
	require.Equal(t, "Item", serr.GetValue("FieldName"))
	require.Equal(t, "map", serr.GetValue("FieldType"))
	// Excel position details: the matched prefix range and data row.
	require.Equal(t, "Item", serr.GetValue(xerrors.KeyColumnName))
	require.Equal(t, "[B...C]2", serr.GetValue(xerrors.KeyDataCellPos))
	require.Equal(t, "[100...200]", serr.GetValue(xerrors.KeyDataCell))

	// Rendered summary carries the code, position, and reason.
	rendered := serr.Error()
	require.Contains(t, rendered, "error[E2029]:")
	require.Contains(t, rendered, "DataCellPos: [B...C]2")
	require.Contains(t, rendered, `horizontal map field "Item" has no cell with a digit suffix`)
}

func TestTableParser_parseHorizontalListWithNoDigitSuffix(t *testing.T) {
	// Realistic shape: a vertical map keyed by ID, with each value containing
	// a horizontal list of predefined unittest.Item elements (columns like
	// "Item1ID", "Item1Num", "Item2ID", "Item2Num"). Verify the proto parses
	// valid data before exercising the error path.
	validSheet := book.NewTableSheet(
		"HorizontalListFieldConf",
		[][]string{
			{"ID", "Item1ID", "Item1Num", "Item2ID", "Item2Num"},
			{"1", "100", "10", "200", "20"},
		})
	if err := newTableParserForTest().Parse(&unittestpb.HorizontalListFieldConf{}, validSheet); err != nil {
		t.Fatalf("valid sheet should parse without error, got: %v", err)
	}

	// Error case: "ItemID"/"ItemNum" share the "Item" prefix but lack the
	// digit suffix that a horizontal list field requires.
	parser := newTableParserForTest()
	sheet := book.NewTableSheet(
		"HorizontalListFieldConf",
		[][]string{
			{"ID", "ItemID", "ItemNum"},
			{"1", "100", "200"},
		})
	err := parser.Parse(&unittestpb.HorizontalListFieldConf{}, sheet)
	require.Error(t, err)
	// Error code: E2029 (no cell with digit suffix for horizontal list field).
	require.ErrorIs(t, err, xerrors.ErrE2029)

	serr := xerrors.Inspect(err)
	require.Equal(t, xerrors.ModuleConf, serr.GetValue(xerrors.KeyModule))
	// Semantic details from the ecode.
	require.Equal(t, "Item", serr.GetValue("FieldName"))
	require.Equal(t, "list", serr.GetValue("FieldType"))
	// Excel position details: the matched prefix range and data row.
	require.Equal(t, "Item", serr.GetValue(xerrors.KeyColumnName))
	require.Equal(t, "[B...C]2", serr.GetValue(xerrors.KeyDataCellPos))
	require.Equal(t, "[100...200]", serr.GetValue(xerrors.KeyDataCell))

	// Rendered summary carries the code, position, and reason.
	rendered := serr.Error()
	require.Contains(t, rendered, "error[E2029]:")
	require.Contains(t, rendered, "DataCellPos: [B...C]2")
	require.Contains(t, rendered, `horizontal list field "Item" has no cell with a digit suffix`)
}

func TestTableParser_parseWithSheetAndBookSep(t *testing.T) {
	parserWithBookSep := NewExtendedSheetParser(context.Background(), "protoconf", "Asia/Shanghai",
		&tableaupb.WorkbookOptions{
			Sep:    ",",
			Subsep: ":",
		},
		&tableaupb.WorksheetOptions{
			Namerow: 1,
			Datarow: 2,
		},
		&SheetParserExtInfo{
			SubdirRewrites: map[string]string{},
			BookFormat:     format.YAML,
		}, SourceLocation{})

	parserWithSheetAndBookSep := NewExtendedSheetParser(context.Background(), "protoconf", "Asia/Shanghai",
		&tableaupb.WorkbookOptions{
			Sep:    ",",
			Subsep: ":",
		},
		&tableaupb.WorksheetOptions{
			Namerow: 1,
			Datarow: 2,
			Sep:     ";",
			Subsep:  "=",
		},
		&SheetParserExtInfo{
			SubdirRewrites: map[string]string{},
			BookFormat:     format.YAML,
		}, SourceLocation{})

	type args struct {
		sheet *book.Sheet
		msg   proto.Message
	}
	tests := []struct {
		name   string
		parser *sheetParser
		args   args
		want   proto.Message
	}{
		{
			name:   "incell map: book-level sep and subsep",
			parser: parserWithBookSep,
			args: args{
				sheet: book.NewTableSheet(
					"SimpleIncellMap",
					[][]string{
						{"Item"},
						{"1:10,2:20,3:30"},
						{"4:40,5:50"},
					}),
				msg: &unittestpb.SimpleIncellMap{},
			},
			want: &unittestpb.SimpleIncellMap{
				ItemMap: map[int32]int32{
					1: 10,
					2: 20,
					3: 30,
					4: 40,
					5: 50,
				},
			},
		},
		{
			name:   "incell map: sheet-level and book-level sep and subsep",
			parser: parserWithSheetAndBookSep,
			args: args{
				sheet: book.NewTableSheet(
					"SimpleIncellMap",
					[][]string{
						{"Item"},
						{"1=10;2=20;3=30"},
						{"4=40;5=50"},
					}),
				msg: &unittestpb.SimpleIncellMap{},
			},
			want: &unittestpb.SimpleIncellMap{
				ItemMap: map[int32]int32{
					1: 10,
					2: 20,
					3: 30,
					4: 40,
					5: 50,
				},
			},
		},
		{
			name:   "incell struct list: book-level sep and subsep",
			parser: parserWithBookSep,
			args: args{
				sheet: book.NewTableSheet(
					"IncellStructList",
					[][]string{
						{"Item"},
						{"1:10,2:20,3:30"},
						{"4:40,5:50"},
					}),
				msg: &unittestpb.IncellStructList{},
			},
			want: &unittestpb.IncellStructList{
				ItemList: []*unittestpb.Item{
					{Id: 1, Num: 10},
					{Id: 2, Num: 20},
					{Id: 3, Num: 30},
					{Id: 4, Num: 40},
					{Id: 5, Num: 50},
				},
			},
		},
		{
			name:   "incell struct list: sheet-level and book-level sep and subsep",
			parser: parserWithSheetAndBookSep,
			args: args{
				sheet: book.NewTableSheet(
					"IncellStructList",
					[][]string{
						{"Item"},
						{"1=10;2=20;3=30"},
						{"4=40;5=50"},
					}),
				msg: &unittestpb.IncellStructList{},
			},
			want: &unittestpb.IncellStructList{
				ItemList: []*unittestpb.Item{
					{Id: 1, Num: 10},
					{Id: 2, Num: 20},
					{Id: 3, Num: 30},
					{Id: 4, Num: 40},
					{Id: 5, Num: 50},
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.parser.Parse(tt.args.msg, tt.args.sheet)
			assert.NoError(t, err)
			if !proto.Equal(tt.want, tt.args.msg) {
				t.Errorf("parser.parseWithSheetAndBookSep() = %v, want %v", tt.args.msg, tt.want)
			}
		})
	}
}

func TestTableParser_parseVerticalUniqueFieldStructList(t *testing.T) {
	type args struct {
		sheet *book.Sheet
	}
	tests := []struct {
		name    string
		parser  *sheetParser
		args    args
		wantErr bool
		err     error
	}{
		{
			name:   "no duplicate key",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"UniqueFieldInVerticalStructList",
					[][]string{
						{"ID", "Name", "Desc"},
						{"1", "Apple", "A kind of delicious fruit."},
						{"2", "Orange", "A kind of sour fruit."},
						{"3", "Banana", "A kind of calorie-rich fruit."},
					}),
			},
			wantErr: false,
		},
		{
			name:   "duplicate id",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"UniqueFieldInVerticalStructList",
					[][]string{
						{"ID", "Name", "Desc"},
						{"1", "Apple", "A kind of delicious fruit."},
						{"1", "Orange", "A kind of sour fruit."},
						{"3", "Banana", "A kind of calorie-rich fruit."},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE2022,
		},
		{
			name:   "duplicate name",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"UniqueFieldInVerticalStructList",
					[][]string{
						{"ID", "Name", "Desc"},
						{"1", "Apple", "A kind of delicious fruit."},
						{"2", "Banana", "A kind of sour fruit."},
						{"3", "Banana", "A kind of calorie-rich fruit."},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE2022,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.parser.Parse(&unittestpb.UniqueFieldInVerticalStructList{}, tt.args.sheet)
			if (err != nil) != tt.wantErr {
				t.Errorf("sheetParser.Parse() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil {
				require.ErrorIs(t, err, tt.err)
			}
		})
	}
}

func TestTableParser_parseVerticalUniqueFieldStructMap(t *testing.T) {
	type args struct {
		sheet *book.Sheet
	}
	tests := []struct {
		name    string
		parser  *sheetParser
		args    args
		wantErr bool
		err     error
	}{
		{
			name:   "no duplicate key",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"VerticalUniqueFieldStructMap",
					[][]string{
						{"MainID", "MainName", "SubID", "SubName"},
						{"1001", "BackPack", "1", "Gold"},
						{"1001", "", "2", "Diamond"},
						{"1001", "", "3", "Ticket"},
						{"1001", "", "4", "Point"},
						{"1002", "Equip", "1", "Weapon"},
						{"1002", "", "2", "Gold"},
					}),
			},
			wantErr: false,
		},
		{
			name:   "duplicate main name",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"VerticalUniqueFieldStructMap",
					[][]string{
						{"MainID", "MainName", "SubID", "SubName"},
						{"1001", "BackPack", "1", "Gold"},
						{"1001", "", "2", "Diamond"},
						{"1001", "", "3", "Ticket"},
						{"1001", "", "4", "Point"},
						{"1002", "BackPack", "1", "Weapon"},
						{"1002", "", "2", "Gold"},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE2022,
		},
		{
			name:   "duplicate sub name",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"VerticalUniqueFieldStructMap",
					[][]string{
						{"MainID", "MainName", "SubID", "SubName"},
						{"1001", "BackPack", "1", "Gold"},
						{"1001", "", "2", "Diamond"},
						{"1001", "", "3", "Ticket"},
						{"1001", "", "4", "Ticket"},
						{"1002", "Equip", "1", "Weapon"},
						{"1002", "", "2", "Gold"},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE2022,
		},
		{
			name:   "duplicate sub id",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"VerticalUniqueFieldStructMap",
					[][]string{
						{"MainID", "MainName", "SubID", "SubName"},
						{"1001", "BackPack", "1", "Gold"},
						{"1001", "", "2", "Diamond"},
						{"1001", "", "3", "Ticket"},
						{"1001", "", "3", "Point"},
						{"1002", "Equip", "1", "Weapon"},
						{"1002", "", "2", "Gold"},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE2005,
		},
		{
			name:   "duplicate incell map key",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"VerticalUniqueFieldStructMap",
					[][]string{
						{"MainID", "MainName", "MainKV", "SubID", "SubName"},
						{"1001", "BackPack", "1:10,2:20,2:30", "1", "Gold"},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE2005,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.parser.Parse(&unittestpb.VerticalUniqueFieldStructMap{}, tt.args.sheet)
			if (err != nil) != tt.wantErr {
				t.Errorf("sheetParser.Parse() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil {
				require.ErrorIs(t, err, tt.err)
			}
		})
	}
}

func TestTableParser_parseVerticalSequenceFieldStructList(t *testing.T) {
	type args struct {
		sheet *book.Sheet
	}
	tests := []struct {
		name    string
		parser  *sheetParser
		args    args
		wantErr bool
		err     error
	}{
		{
			name:   "in sequence",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"SequenceFieldInVerticalStructList",
					[][]string{
						{"ID", "Name", "Num"},
						{"1", "Apple", "12345"},
						{"2", "Orange", "12346"},
						{"3", "Banana", "12347"},
					}),
			},
			wantErr: false,
		},
		{
			name:   "id not sequence",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"SequenceFieldInVerticalStructList",
					[][]string{
						{"ID", "Name", "Num"},
						{"1", "Apple", "12345"},
						{"11", "Orange", "12346"},
						{"111", "Banana", "12347"},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE2003,
		},
		{
			name:   "num not sequence",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"SequenceFieldInVerticalStructList",
					[][]string{
						{"ID", "Name", "Num"},
						{"1", "Apple", "12345"},
						{"2", "Orange", "23456"},
						{"3", "Banana", "34567"},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE2003,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.parser.Parse(&unittestpb.SequenceFieldInVerticalStructList{}, tt.args.sheet)
			if (err != nil) != tt.wantErr {
				t.Errorf("sheetParser.Parse() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil {
				require.ErrorIs(t, err, tt.err)
			}
		})
	}
}

func TestTableParser_parseVerticalSequenceFieldStructMap(t *testing.T) {
	type args struct {
		sheet *book.Sheet
	}
	tests := []struct {
		name    string
		parser  *sheetParser
		args    args
		wantErr bool
		err     error
	}{
		{
			name:   "in sequence",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"VerticalSequenceFieldStructMap",
					[][]string{
						{"MainID", "SubID", "SubName"},
						{"1001", "1", "Gold"},
						{"1001", "2", "Diamond"},
						{"1001", "3", "Ticket"},
						{"1001", "4", "Point"},
						{"1002", "1", "Weapon"},
						{"1002", "2", "Gold"},
					}),
			},
			wantErr: false,
		},
		{
			name:   "main id not sequence",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"VerticalSequenceFieldStructMap",
					[][]string{
						{"MainID", "SubID", "SubName"},
						{"1001", "1", "Gold"},
						{"1001", "2", "Diamond"},
						{"1002", "1", "Weapon"},
						{"1002", "2", "Gold"},
						{"1001", "3", "Ticket"},
						{"1001", "4", "Point"},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE2003,
		},
		{
			name:   "sub id not sequence",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"VerticalSequenceFieldStructMap",
					[][]string{
						{"MainID", "SubID", "SubName"},
						{"1001", "1", "Gold"},
						{"1001", "2", "Diamond"},
						{"1001", "4", "Point"},
						{"1002", "1", "Weapon"},
						{"1002", "2", "Gold"},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE2003,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.parser.Parse(&unittestpb.VerticalSequenceFieldStructMap{}, tt.args.sheet)
			if (err != nil) != tt.wantErr {
				t.Errorf("sheetParser.Parse() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil {
				require.ErrorIs(t, err, tt.err)
			}
		})
	}
}

func TestTableParser_parseVerticalSequenceFieldKeyedList(t *testing.T) {
	type args struct {
		sheet *book.Sheet
	}
	tests := []struct {
		name    string
		parser  *sheetParser
		args    args
		wantErr bool
		err     error
	}{
		{
			name:   "sequence conditions met",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"SequenceKeyInVerticalKeyedList",
					[][]string{
						{"ID", "PropID", "PropName"},
						{"1", "1", "attack"},
						{"1", "2", "defence"},
						{"2", "1", "attack"},
						{"2", "3", "crit"},
						{"3", "1", "attack"},
						{"3", "2", "defence"},
						{"3", "4", "evade"},
					}),
			},
			wantErr: false,
		},
		{
			name:   "key not sequence",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"SequenceKeyInVerticalKeyedList",
					[][]string{
						{"ID", "PropID", "PropName"},
						{"1", "1", "attack"},
						{"1", "2", "defence"},
						{"3", "1", "attack"},
						{"3", "2", "defence"},
						{"3", "4", "evade"},
						{"2", "1", "attack"},
						{"2", "3", "crit"},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE2003,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.parser.Parse(&unittestpb.SequenceKeyInVerticalKeyedList{}, tt.args.sheet)
			if (err != nil) != tt.wantErr {
				t.Errorf("sheetParser.Parse() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil {
				require.ErrorIs(t, err, tt.err)
			}
		})
	}
}

func TestTableParser_parseTaskConf(t *testing.T) {
	type args struct {
		sheet *book.Sheet
	}
	tests := []struct {
		name    string
		parser  *sheetParser
		args    args
		want    proto.Message
		wantErr bool
		err     error
	}{
		{
			// Pvp has non-sequential field tag numbers: type=1, health=4, damage=3.
			// Field columns must be mapped by definition order (Field1→type, Field2→health, Field3→damage),
			// not by tag number order (Field1→type, Field3→damage, Field4→health).
			name:   "union value message with non-sequential field tag numbers",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"TaskConf",
					[][]string{
						{"ID", "TargetType", "TargetField1", "TargetField2", "TargetField3"},
						{"1", "PVP", "10", "200", "500"},
					}),
			},
			want: &unittestpb.TaskConf{
				TaskMap: map[int32]*unittestpb.TaskConf_Task{
					1: {
						Id: 1,
						Target: &unittestpb.Target{
							Type: unittestpb.Target_TYPE_PVP,
							Value: &unittestpb.Target_Pvp_{
								Pvp: &unittestpb.Target_Pvp{
									Type:   10,  // Field1 → type (definition order 1st, tag=1)
									Health: 200, // Field2 → health (definition order 2nd, tag=4)
									Damage: 500, // Field3 → damage (definition order 3rd, tag=3)
								},
							},
						},
					},
				},
			},
			wantErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg := &unittestpb.TaskConf{}
			err := tt.parser.Parse(msg, tt.args.sheet)
			if (err != nil) != tt.wantErr {
				t.Errorf("sheetParser.Parse() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil {
				require.ErrorIs(t, err, tt.err)
				return
			}
			if !proto.Equal(tt.want, msg) {
				t.Errorf("sheetParser.Parse() = %v, want %v", msg, tt.want)
			}
		})
	}
}

func TestTableParser_parseFieldPresentMap(t *testing.T) {
	type args struct {
		sheet *book.Sheet
	}
	tests := []struct {
		name    string
		parser  *sheetParser
		args    args
		wantErr bool
		err     error
	}{
		{
			name:   "all fields present",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"FieldPresentMap",
					[][]string{
						{"ID", "WeaponName", "WeaponRarity", "Info", "Hero", "Attr", "Target"},
						{"1", "sword", "2", "1,10", "1,2,3", "hp:10,atk:20,def:30", "type:TYPE_PVP pvp:{type:1 damage:2}"},
					}),
			},
			wantErr: false,
		},
		{
			name:   "first field of horizontal struct not present",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"FieldPresentMap",
					[][]string{
						{"ID", "WeaponName", "WeaponRarity", "Info", "Hero", "Attr", "Target"},
						{"1", "", "2", "1,10", "1,2,3", "hp:10,atk:20,def:30", "type:TYPE_PVP pvp:{type:1 damage:2}"},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE2011,
		},
		{
			name:   "incell struct field not present",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"FieldPresentMap",
					[][]string{
						{"ID", "WeaponName", "WeaponRarity", "Info", "Hero", "Attr", "Target"},
						{"1", "sword", "2", "", "1,2,3", "hp:10,atk:20,def:30", "type:TYPE_PVP pvp:{type:1 damage:2}"},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE2011,
		},
		{
			name:   "incell list field not present",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"FieldPresentMap",
					[][]string{
						{"ID", "WeaponName", "WeaponRarity", "Info", "Hero", "Attr", "Target"},
						{"1", "sword", "2", "1,10", "", "hp:10,atk:20,def:30", "type:TYPE_PVP pvp:{type:1 damage:2}"},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE2011,
		},
		{
			name:   "incell map field not present",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"FieldPresentMap",
					[][]string{
						{"ID", "WeaponName", "WeaponRarity", "Info", "Hero", "Attr", "Target"},
						{"1", "sword", "2", "1,10", "1,2,3", "", "type:TYPE_PVP pvp:{type:1 damage:2}"},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE2011,
		},
		{
			name:   "incell union field not present",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"FieldPresentMap",
					[][]string{
						{"ID", "WeaponName", "WeaponRarity", "Info", "Hero", "Attr", "Target"},
						{"1", "sword", "2", "1,10", "1,2,3", "hp:10,atk:20,def:30", ""},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE2011,
		},
		{
			name:   "incell struct with too many parts",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"FieldPresentMap",
					[][]string{
						{"ID", "WeaponName", "WeaponRarity", "Info", "Hero", "Attr", "Target"},
						{"1", "sword", "2", "1,10,20", "1,2,3", "hp:10,atk:20,def:30", "type:TYPE_PVP pvp:{type:1 damage:2}"},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE2031,
		},
		{
			name:   "incell struct with fewer parts still ok",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"FieldPresentMap",
					[][]string{
						{"ID", "WeaponName", "WeaponRarity", "Info", "Hero", "Attr", "Target"},
						{"1", "sword", "2", "1", "1,2,3", "hp:10,atk:20,def:30", "type:TYPE_PVP pvp:{type:1 damage:2}"},
					}),
			},
			wantErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.parser.Parse(&unittestpb.FieldPresentMap{}, tt.args.sheet)
			if (err != nil) != tt.wantErr {
				t.Errorf("sheetParser.Parse() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil {
				require.ErrorIs(t, err, tt.err)
			}
		})
	}
}

func TestTableParser_parseIncellStructTooManyPartsReportsSep(t *testing.T) {
	parser := newTableParserForTest()
	sheet := book.NewTableSheet(
		"FieldPresentMap",
		[][]string{
			{"ID", "WeaponName", "WeaponRarity", "Info", "Hero", "Attr", "Target"},
			{"1", "sword", "2", "1,10,20", "1,2,3", "hp:10,atk:20,def:30", "type:TYPE_PVP pvp:{type:1 damage:2}"},
		})
	err := parser.Parse(&unittestpb.FieldPresentMap{}, sheet)
	require.ErrorIs(t, err, xerrors.ErrE2031)

	serr := xerrors.Inspect(err)
	require.Equal(t, ",", serr.GetValue("Sep"))
	require.Equal(t, "unittest.FieldPresentMap.Player.Info", serr.GetValue("TypeName"))
	rendered := serr.Error()
	require.Contains(t, rendered, "error[E2031]:")
	require.Contains(t, rendered, `sep: ","`)
	require.Contains(t, rendered, `incell struct "unittest.FieldPresentMap.Player.Info"`)
}

func TestTableParser_parseVerticalAggregationConsistency(t *testing.T) {
	type args struct {
		sheet *book.Sheet
	}
	tests := []struct {
		name    string
		parser  *sheetParser
		args    args
		wantErr bool
		err     error
	}{
		{
			name:   "hero_name same in both rows - should not error",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"VerticalAggregationMap",
					[][]string{
						{"HeroID", "HeroName", "Level", "Exp"},
						{"1001", "Warrior", "1", "100"},
						{"1001", "Warrior", "2", "200"},
					}),
			},
			wantErr: false,
		},
		{
			name:   "hero_name only in first row - should not error",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"VerticalAggregationMap",
					[][]string{
						{"HeroID", "HeroName", "Level", "Exp"},
						{"1001", "Warrior", "1", "100"},
						{"1001", "", "2", "200"},
					}),
			},
			wantErr: false,
		},
		{
			name:   "hero_name only in second row - should not error",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"VerticalAggregationMap",
					[][]string{
						{"HeroID", "HeroName", "Level", "Exp"},
						{"1001", "", "1", "100"},
						{"1001", "Warrior", "2", "200"},
					}),
			},
			wantErr: false,
		},
		{
			name:   "hero_name different in both rows - should error E2023",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"VerticalAggregationMap",
					[][]string{
						{"HeroID", "HeroName", "Level", "Exp"},
						{"1001", "Warrior", "1", "100"},
						{"1001", "Mage", "2", "200"},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE2023,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.parser.Parse(&unittestpb.VerticalAggregationMap{}, tt.args.sheet)
			if (err != nil) != tt.wantErr {
				t.Errorf("sheetParser.Parse() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil {
				require.ErrorIs(t, err, tt.err)
			}
		})
	}
}

func TestTableParser_parseIncellKeyedListWithDuplicateElements(t *testing.T) {
	type args struct {
		sheet *book.Sheet
	}
	tests := []struct {
		name    string
		parser  *sheetParser
		args    args
		wantErr bool
		err     error
	}{
		{
			name:   "no duplicate elements in incell keyed-list - should not error",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"IncellKeyedList",
					[][]string{
						{"ID", "Type", "Item"},
						{"1,2,3", "FRUIT_TYPE_APPLE,FRUIT_TYPE_ORANGE,FRUIT_TYPE_BANANA", ""},
					}),
			},
			wantErr: false,
		},
		{
			name:   "duplicate elements in scalar incell keyed-list - should error E2028",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"IncellKeyedList",
					[][]string{
						{"ID", "Type", "Item"},
						{"1,2,2,3", "FRUIT_TYPE_APPLE,FRUIT_TYPE_ORANGE,FRUIT_TYPE_BANANA", ""},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE2028,
		},
		{
			name:   "duplicate elements in enum incell keyed-list - should error E2028",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"IncellKeyedList",
					[][]string{
						{"ID", "Type", "Item"},
						{"1,2,3", "FRUIT_TYPE_APPLE,FRUIT_TYPE_ORANGE,FRUIT_TYPE_ORANGE", ""},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE2028,
		},
		{
			name:   "inconsistent value in aggregated incell keyed-list - should error E2023",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"IncellKeyedList",
					[][]string{
						{"ID", "Type", "Item"},
						{"1,2,3", "FRUIT_TYPE_APPLE,FRUIT_TYPE_ORANGE", ""},
						{"4,5,6", "FRUIT_TYPE_BANANA", ""},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE2023,
		},
		{
			name:   "no duplicate elements in message incell keyed-list - should not error",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"IncellKeyedList",
					[][]string{
						{"ID", "Type", "Item"},
						{"1", "FRUIT_TYPE_APPLE", "1:10,2:20,3:30"},
					}),
			},
			wantErr: false,
		},
		{
			name:   "duplicate elements in message incell keyed-list (same key, same value) - should error E2028",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"IncellKeyedList",
					[][]string{
						{"ID", "Type", "Item"},
						{"1", "FRUIT_TYPE_APPLE", "1:10,2:20,1:10"},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE2028,
		},
		{
			name:   "duplicate elements in message incell keyed-list (same key, different value) - should error E2028",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"IncellKeyedList",
					[][]string{
						{"ID", "Type", "Item"},
						{"1", "FRUIT_TYPE_APPLE", "1:10,2:20,1:99"},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE2028,
		},
		{
			name:   "duplicate elements across rows in aggregated message incell keyed-list (same key, same value) - should error E2028",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"IncellKeyedList",
					[][]string{
						{"ID", "Type", "Item"},
						{"1", "FRUIT_TYPE_APPLE", "1:10,2:20"},
						{"2", "FRUIT_TYPE_APPLE", "3:30,1:10"},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE2028,
		},
		{
			name:   "duplicate elements across rows in aggregated message incell keyed-list (same key, different value) - should error E2028",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"IncellKeyedList",
					[][]string{
						{"ID", "Type", "Item"},
						{"1", "FRUIT_TYPE_APPLE", "1:10,2:20"},
						{"2", "FRUIT_TYPE_APPLE", "3:30,1:99"},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE2028,
		},
		{
			name:   "distinct keys across rows in aggregated message incell keyed-list - should not error",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"IncellKeyedList",
					[][]string{
						{"ID", "Type", "Item"},
						{"1", "FRUIT_TYPE_APPLE", "1:10,2:20"},
						{"2", "FRUIT_TYPE_APPLE", "3:30,4:40"},
					}),
			},
			wantErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.parser.Parse(&unittestpb.IncellKeyedList{}, tt.args.sheet)
			if (err != nil) != tt.wantErr {
				t.Errorf("sheetParser.Parse() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil {
				require.ErrorIs(t, err, tt.err)
			}
		})
	}
}

func TestTableParser_parseHorizontalAggregateMap(t *testing.T) {
	type args struct {
		sheet *book.Sheet
	}
	tests := []struct {
		name    string
		parser  *sheetParser
		args    args
		want    proto.Message
		wantErr bool
		err     error
	}{
		{
			name:   "aggregate horizontal map across rows - should merge entries",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"HorizontalAggregateMap",
					[][]string{
						{"HeroID", "Item1ID", "Item1Num", "Item2ID", "Item2Num"},
						{"1", "101", "10", "", ""},
						{"1", "102", "20", "", ""},
					}),
			},
			want: &unittestpb.HorizontalAggregateMap{
				HeroMap: map[uint32]*unittestpb.HorizontalAggregateMap_Hero{
					1: {
						HeroId: 1,
						ItemMap: map[uint32]*unittestpb.Item{
							101: {Id: 101, Num: 10},
							102: {Id: 102, Num: 20},
						},
					},
				},
			},
			wantErr: false,
		},
		{
			name:   "aggregate horizontal map with duplicate key across rows - should error E2005",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"HorizontalAggregateMap",
					[][]string{
						{"HeroID", "Item1ID", "Item1Num", "Item2ID", "Item2Num"},
						{"1", "101", "10", "", ""},
						{"1", "101", "20", "", ""},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE2005,
		},
		{
			name:   "multiple heroes with aggregate horizontal map",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"HorizontalAggregateMap",
					[][]string{
						{"HeroID", "Item1ID", "Item1Num", "Item2ID", "Item2Num"},
						{"1", "101", "10", "", ""},
						{"1", "102", "20", "", ""},
						{"2", "201", "30", "202", "40"},
					}),
			},
			want: &unittestpb.HorizontalAggregateMap{
				HeroMap: map[uint32]*unittestpb.HorizontalAggregateMap_Hero{
					1: {
						HeroId: 1,
						ItemMap: map[uint32]*unittestpb.Item{
							101: {Id: 101, Num: 10},
							102: {Id: 102, Num: 20},
						},
					},
					2: {
						HeroId: 2,
						ItemMap: map[uint32]*unittestpb.Item{
							201: {Id: 201, Num: 30},
							202: {Id: 202, Num: 40},
						},
					},
				},
			},
			wantErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg := &unittestpb.HorizontalAggregateMap{}
			err := tt.parser.Parse(msg, tt.args.sheet)
			if (err != nil) != tt.wantErr {
				t.Errorf("sheetParser.Parse() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil {
				require.ErrorIs(t, err, tt.err)
				return
			}
			if tt.want != nil && !proto.Equal(tt.want, msg) {
				t.Errorf("sheetParser.Parse() = %v, want %v", msg, tt.want)
			}
		})
	}
}

func TestTableParser_parseHorizontalAggregateList(t *testing.T) {
	type args struct {
		sheet *book.Sheet
	}
	tests := []struct {
		name    string
		parser  *sheetParser
		args    args
		want    proto.Message
		wantErr bool
		err     error
	}{
		{
			name:   "aggregate horizontal list across rows - should append elements",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"HorizontalAggregateList",
					[][]string{
						{"HeroID", "Param1ID", "Param1Num", "Param2ID", "Param2Num"},
						{"1", "101", "10", "", ""},
						{"1", "102", "20", "", ""},
					}),
			},
			want: &unittestpb.HorizontalAggregateList{
				HeroMap: map[uint32]*unittestpb.HorizontalAggregateList_Hero{
					1: {
						HeroId: 1,
						ParamList: []*unittestpb.Item{
							{Id: 101, Num: 10},
							{Id: 102, Num: 20},
						},
					},
				},
			},
			wantErr: false,
		},
		{
			name:   "aggregate horizontal list with multiple entries per row",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"HorizontalAggregateList",
					[][]string{
						{"HeroID", "Param1ID", "Param1Num", "Param2ID", "Param2Num"},
						{"1", "101", "10", "102", "20"},
						{"1", "103", "30", "", ""},
					}),
			},
			want: &unittestpb.HorizontalAggregateList{
				HeroMap: map[uint32]*unittestpb.HorizontalAggregateList_Hero{
					1: {
						HeroId: 1,
						ParamList: []*unittestpb.Item{
							{Id: 101, Num: 10},
							{Id: 102, Num: 20},
							{Id: 103, Num: 30},
						},
					},
				},
			},
			wantErr: false,
		},
		{
			name:   "multiple heroes with aggregate horizontal list",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"HorizontalAggregateList",
					[][]string{
						{"HeroID", "Param1ID", "Param1Num", "Param2ID", "Param2Num"},
						{"1", "101", "10", "", ""},
						{"1", "102", "20", "", ""},
						{"2", "201", "30", "202", "40"},
					}),
			},
			want: &unittestpb.HorizontalAggregateList{
				HeroMap: map[uint32]*unittestpb.HorizontalAggregateList_Hero{
					1: {
						HeroId: 1,
						ParamList: []*unittestpb.Item{
							{Id: 101, Num: 10},
							{Id: 102, Num: 20},
						},
					},
					2: {
						HeroId: 2,
						ParamList: []*unittestpb.Item{
							{Id: 201, Num: 30},
							{Id: 202, Num: 40},
						},
					},
				},
			},
			wantErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg := &unittestpb.HorizontalAggregateList{}
			err := tt.parser.Parse(msg, tt.args.sheet)
			if (err != nil) != tt.wantErr {
				t.Errorf("sheetParser.Parse() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil {
				require.ErrorIs(t, err, tt.err)
				return
			}
			if tt.want != nil && !proto.Equal(tt.want, msg) {
				t.Errorf("sheetParser.Parse() = %v, want %v", msg, tt.want)
			}
		})
	}
}

func TestTableParser_parseIncellConsistencyWithoutAggregate(t *testing.T) {
	type args struct {
		sheet *book.Sheet
	}
	tests := []struct {
		name    string
		parser  *sheetParser
		args    args
		want    proto.Message
		wantErr bool
		err     error
	}{
		{
			name:   "incell list same value across rows - should not error",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"IncellList",
					[][]string{
						{"Value", "Flavor", "Item"},
						{"1,2,3", "Fragrant,Sour", "1:10,2:20"},
						{"1,2,3", "Fragrant,Sour", "1:10,2:20"},
					}),
			},
			wantErr: false,
		},
		{
			name:   "incell list different value across rows - should error E2023",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"IncellList",
					[][]string{
						{"Value", "Flavor", "Item"},
						{"1,2,3", "Fragrant,Sour", "1:10,2:20"},
						{"4,5,6", "Sweet", "3:30"},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE2023,
		},
		{
			name:   "incell map aggregate across rows - should merge entries",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"SimpleIncellMap",
					[][]string{
						{"Item"},
						{"1:10,2:20"},
						{"3:30,4:40"},
					}),
			},
			want: &unittestpb.SimpleIncellMap{
				ItemMap: map[int32]int32{
					1: 10,
					2: 20,
					3: 30,
					4: 40,
				},
			},
			wantErr: false,
		},
		{
			name:   "incell map aggregate with duplicate key across rows - should error E2005",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"SimpleIncellMap",
					[][]string{
						{"Item"},
						{"1:10,2:20"},
						{"2:30,3:40"},
					}),
			},
			wantErr: true,
			err:     xerrors.ErrE2005,
		},
		{
			name:   "incell struct list aggregate across rows - should append elements",
			parser: newTableParserForTest(),
			args: args{
				sheet: book.NewTableSheet(
					"IncellStructList",
					[][]string{
						{"Item"},
						{"1:10,2:20"},
						{"3:30,4:40"},
					}),
			},
			want: &unittestpb.IncellStructList{
				ItemList: []*unittestpb.Item{
					{Id: 1, Num: 10},
					{Id: 2, Num: 20},
					{Id: 3, Num: 30},
					{Id: 4, Num: 40},
				},
			},
			wantErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var msg proto.Message
			switch tt.args.sheet.Name {
			case "IncellList":
				msg = &unittestpb.IncellList{}
			case "SimpleIncellMap":
				msg = &unittestpb.SimpleIncellMap{}
			case "IncellStructList":
				msg = &unittestpb.IncellStructList{}
			}
			err := tt.parser.Parse(msg, tt.args.sheet)
			if (err != nil) != tt.wantErr {
				t.Errorf("sheetParser.Parse() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil {
				require.ErrorIs(t, err, tt.err)
				return
			}
			if tt.want != nil && !proto.Equal(tt.want, msg) {
				t.Errorf("sheetParser.Parse() = %v, want %v", msg, tt.want)
			}
		})
	}
}
