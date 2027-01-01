package confgen

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"buf.build/go/protovalidate"
	"github.com/tableauio/tableau/format"
	"github.com/tableauio/tableau/internal/confgen/fieldprop"
	"github.com/tableauio/tableau/internal/importer"
	"github.com/tableauio/tableau/internal/importer/book"
	"github.com/tableauio/tableau/internal/profile"
	"github.com/tableauio/tableau/internal/types"
	"github.com/tableauio/tableau/internal/x/xerrors"
	"github.com/tableauio/tableau/internal/x/xfs"
	"github.com/tableauio/tableau/internal/x/xproto"
	"github.com/tableauio/tableau/options"
	"github.com/tableauio/tableau/proto/tableaupb"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
)

type sheetExporter struct {
	OutputDir string
	OutputOpt *options.ConfOutputOption // output settings.
	validator protovalidate.Validator   // validator with extension type resolver.
	collector *xerrors.Collector        // collector for one worksheet message.
}

// NewSheetExporter creates a new sheet exporter.
func NewSheetExporter(outputDir string, output *options.ConfOutputOption, validator protovalidate.Validator, collector *xerrors.Collector) *sheetExporter {
	return &sheetExporter{
		OutputDir: outputDir,
		OutputOpt: output,
		validator: validator,
		collector: collector,
	}
}

// ScatterAndExport parses multiple importer infos into standalone protomsgs,
// then export them to standalone files.
func (x *sheetExporter) ScatterAndExport(info *SheetInfo,
	mainImpInfo importer.ImporterInfo,
	impInfos ...importer.ImporterInfo) error {
	// exported conf name pattern is : [ParentDir/]<BookName>_<SheetName>
	getExportedConfName := func(info *SheetInfo, impInfo importer.ImporterInfo) string {
		sheetName := getRealSheetName(info, impInfo)
		// here filename has no ext suffix
		var filename string
		if info.SheetOpts.ScatterWithoutBookName {
			filename = sheetName
		} else {
			filename = fmt.Sprintf("%s_%s", impInfo.BookName(), sheetName)
		}
		if info.SheetOpts.WithParentDir {
			parentDirName := xfs.GetDirectParentDirName(impInfo.Filename())
			return filepath.Join(parentDirName, filename)
		}
		return filename
	}
	// parse main sheet
	mainMsg, err := parseMessageFromOneImporter(info, x.collector, mainImpInfo)
	if err != nil {
		return err
	}
	mainName := getExportedConfName(info, mainImpInfo)
	err = storeMessage(mainMsg, mainName, info.LocationName, x.OutputDir, x.OutputOpt, x.validator)
	if err != nil {
		return err
	}

	g := x.collector.NewGroup(context.Background())
	for _, impInfo := range impInfos {
		// map-reduce: map jobs for concurrent processing
		g.Go(func(ctx context.Context) error {
			msg, err := parseMessageFromOneImporter(info, x.collector, impInfo)
			if err != nil {
				return err
			}
			name := getExportedConfName(info, impInfo)
			if info.SheetOpts.Patch == tableaupb.Patch_PATCH_MERGE {
				if info.ExtInfo.DryRun == options.DryRunPatch {
					clonedMainMsg := proto.Clone(mainMsg)
					if err = xproto.PatchMessage(clonedMainMsg, msg); err != nil {
						return err
					}
					msg = clonedMainMsg
				} else {
					return storePatchMergeMessage(msg, name, info.LocationName, x.OutputDir, x.OutputOpt)
				}
			}
			return storeMessage(msg, name, info.LocationName, x.OutputDir, x.OutputOpt, x.validator)
		})
	}
	return g.Wait()
}

// MergeAndExport parses multiple importer infos and merges them into one
// protomsg, then exports it to a unified file.
func (x *sheetExporter) MergeAndExport(info *SheetInfo,
	mainImpInfo importer.ImporterInfo,
	impInfos ...importer.ImporterInfo) error {
	// append main
	allImpInfos := append(impInfos, importer.ImporterInfo{Importer: mainImpInfo})
	protomsg, err := ParseMessage(info, x.collector, allImpInfos...)
	if err != nil {
		return err
	}
	// exported conf name pattern is : [ParentDir/]<SheetName>
	getExportedConfName := func(info *SheetInfo, impInfo importer.ImporterInfo) string {
		// here filename has no ext suffix
		filename := string(info.MD.Name())
		if info.SheetOpts.WithParentDir {
			parentDirName := xfs.GetDirectParentDirName(impInfo.Filename())
			return filepath.Join(parentDirName, filename)
		}
		return filename
	}
	name := getExportedConfName(info, mainImpInfo)
	return storeMessage(protomsg, name, info.LocationName, x.OutputDir, x.OutputOpt, x.validator)
}

type oneMsg struct {
	protomsg  proto.Message
	bookName  string
	sheetName string
}

// ParseMessage parses multiple importer infos into one protomsg.
func ParseMessage(info *SheetInfo, messageCollector *xerrors.Collector, impInfos ...importer.ImporterInfo) (proto.Message, error) {
	if len(impInfos) == 0 {
		return nil, xerrors.NewKV("no importer to be parsed", append(info.schemaFields(),
			xerrors.KeyPrimaryBookName, info.PrimaryBookName,
			xerrors.KeySheetName, info.SheetOpts.Name,
			xerrors.KeyPBMessage, string(info.MD.Name()))...)
	} else if len(impInfos) == 1 {
		protomsg, err := parseMessageFromOneImporter(info, messageCollector, impInfos[0])
		if err != nil {
			return nil, err
		}
		return protomsg, nil
	}

	// NOTE: use map-reduce pattern to accelerate parsing multiple importer infos.
	var mu sync.Mutex // guard msgs
	var msgs []oneMsg

	g := messageCollector.NewGroup(context.Background())
	for _, impInfo := range impInfos {
		// map-reduce: map jobs for concurrent processing
		g.Go(func(ctx context.Context) error {
			bookName := getRelBookName(info.ExtInfo.InputDir, impInfo.Filename())
			sheetName := getRealSheetName(info, impInfo)
			protomsg, err := parseMessageFromOneImporter(info, messageCollector, impInfo)
			if err != nil {
				return xerrors.WrapKV(err,
					xerrors.KeyBookName, bookName,
					xerrors.KeySheetName, sheetName,
					xerrors.KeyPrimaryBookName, info.PrimaryBookName,
					xerrors.KeyPrimarySheetName, info.SheetOpts.Name)
			}
			mu.Lock()
			msgs = append(msgs, oneMsg{
				protomsg:  protomsg,
				bookName:  bookName,
				sheetName: sheetName,
			})
			mu.Unlock()
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}

	// map-reduce: reduce results to one
	mainMsg := dynamicpb.NewMessage(info.MD) // treat the first one as main msg
	for i := 0; i < len(msgs); i++ {
		msg := msgs[i]
		err := xproto.Merge(mainMsg, msg.protomsg)
		if err != nil {
			if errors.Is(err, xproto.ErrDuplicateKey) {
				// find the already existed key before
				for j := 0; j < i; j++ {
					prevMsg := msgs[j]
					err := xproto.CheckMapDuplicateKey(prevMsg.protomsg, msg.protomsg)
					if err != nil {
						bookNames := prevMsg.bookName + ", " + msg.bookName
						sheetNames := prevMsg.sheetName + ", " + msg.sheetName
						return nil, xerrors.WrapKV(err, append(info.schemaFields(),
							xerrors.KeyBookName, bookNames,
							xerrors.KeySheetName, sheetNames,
							xerrors.KeyPBMessage, string(info.MD.Name()))...)
					}
				}
			}
			return nil, xerrors.WrapKV(err, append(info.schemaFields(),
				xerrors.KeyBookName, msg.bookName,
				xerrors.KeySheetName, msg.sheetName,
				xerrors.KeyPBMessage, string(info.MD.Name()))...)
		}
	}
	return mainMsg, nil
}

func parseMessageFromOneImporter(info *SheetInfo, messageCollector *xerrors.Collector, impInfo importer.ImporterInfo) (proto.Message, error) {
	sheetName := getRealSheetName(info, impInfo)
	sheet := impInfo.GetSheet(sheetName)
	if sheet == nil {
		bookName := getRelBookName(info.ExtInfo.InputDir, impInfo.Filename())
		err := xerrors.E0001(sheetName, bookName)
		return nil, xerrors.WrapKV(err, append(info.schemaFields(),
			xerrors.KeyBookName, bookName, xerrors.KeySheetName, sheetName, xerrors.KeyPBMessage, string(info.MD.Name()))...)
	}
	parser := NewExtendedSheetParser(
		context.Background(), info.ProtoPackage, info.LocationName, info.BookOpts, info.SheetOpts, info.ExtInfo,
		SourceLocation{BookName: getRelBookName(info.ExtInfo.InputDir, impInfo.Filename()), SheetName: sheetName},
	)
	// Overwrite the default single-error collector (set by NewExtendedSheetParser for
	// fail-fast use) with a child collector scoped to this sheet and capped at
	// maxErrorsPerSheet, so one imported sheet cannot exhaust the book collector.
	maxErrorsPerSheet := options.DefaultMaxErrorsPerSheet
	if info.ExtInfo.ErrorLimit != nil {
		maxErrorsPerSheet = info.ExtInfo.ErrorLimit.MaxErrorsPerSheet
	}
	bookName := getRelBookName(info.ExtInfo.InputDir, impInfo.Filename())
	parser.sheetCollector = messageCollector.NewChild(maxErrorsPerSheet, append(info.schemaFields(),
		xerrors.KeyModule, xerrors.ModuleConf,
		xerrors.KeyBookName, bookName,
		xerrors.KeySheetName, sheetName,
		xerrors.KeyPrimaryBookName, info.PrimaryBookName,
		xerrors.KeyPrimarySheetName, info.SheetOpts.Name,
		xerrors.KeyPBMessage, string(info.MD.Name()))...)
	protomsg := dynamicpb.NewMessage(info.MD)
	var parseErr error
	if info.ExtInfo.SheetParserMetrics == nil {
		parseErr = parser.Parse(protomsg, sheet)
	} else {
		key := profile.SheetMetricKey{Book: bookName, Sheet: sheetName, Detail: string(info.MD.FullName())}
		parseErr = info.ExtInfo.SheetParserMetrics.Measure(parser.ctx, "confgen", key, sheet, func(ctx context.Context) error {
			parser.ctx = ctx
			return parser.Parse(protomsg, sheet)
		})
	}
	if parseErr != nil {
		return nil, xerrors.WrapKV(parseErr,
			xerrors.KeyModule, xerrors.ModuleConf,
			xerrors.KeyBookName, bookName,
			xerrors.KeySheetName, sheetName,
			xerrors.KeyPBMessage, string(info.MD.Name()))
	}
	return protomsg, nil
}

type SheetInfo struct {
	ProtoPackage    string
	LocationName    string
	PrimaryBookName string
	MD              protoreflect.MessageDescriptor
	BookOpts        *tableaupb.WorkbookOptions
	SheetOpts       *tableaupb.WorksheetOptions

	ExtInfo *SheetParserExtInfo
}

// schemaFields records configured sources separately from actual shard locations.
func (si *SheetInfo) schemaFields() []any {
	var fields []any
	if alias := si.BookOpts.GetAlias(); alias != "" {
		fields = append(fields, xerrors.KeyBookAlias, alias)
	}
	if alias := string(si.MD.Name()); alias != si.SheetOpts.GetName() {
		fields = append(fields, xerrors.KeySheetAlias, alias)
	}
	if merger := si.SheetOpts.GetMerger(); len(merger) != 0 {
		fields = append(fields, xerrors.KeyMerger, merger)
	}
	if scatter := si.SheetOpts.GetScatter(); len(scatter) != 0 {
		fields = append(fields, xerrors.KeyScatter, scatter)
	}
	return fields
}

func (si *SheetInfo) HasScatter() bool {
	return len(si.SheetOpts.GetScatter()) != 0
}

func (si *SheetInfo) HasMerger() bool {
	return len(si.SheetOpts.GetMerger()) != 0
}

func (si *SheetInfo) BookName() string {
	return si.PrimaryBookName
}

func (si *SheetInfo) SheetName() string {
	return si.SheetOpts.GetName()
}

type sheetParser struct {
	ProtoPackage   string
	LocationName   string
	source         SourceLocation
	ctx            context.Context
	bookOpts       *tableaupb.WorkbookOptions
	sheetOpts      *tableaupb.WorksheetOptions
	extInfo        *SheetParserExtInfo
	sheetCollector *xerrors.Collector // sheet-level collector

	// cached maps and lists with cardinality
	cards     map[string]*cardInfo   // map/list field card prefix -> cardInfo
	keyOrders map[string]*orderField // key order per map or keyed list
	// fields caches descriptor-derived metadata for this parser. Some values are
	// filled lazily; one sheetParser handles one parse call, so no synchronization
	// is needed.
	fields map[protoreflect.FieldDescriptor]*Field
}

type cardInfo struct {
	// option field name -> uniqueField
	uniqueFields map[string]*uniqueField
	// option field name -> sequenceField
	sequenceFields map[string]*sequenceField
	// option field name -> orderField
	orderFields map[string]*orderField
}

type uniqueField struct {
	fd protoreflect.FieldDescriptor
	// value set: map[string]bool
	values   map[string]bool
	optional bool
}

type sequenceField struct {
	fd         protoreflect.FieldDescriptor
	sequence   int64
	valueCount int64 // value count in sequence
}

type orderField struct {
	fd        protoreflect.FieldDescriptor
	order     tableaupb.Order
	currValue protoreflect.Value
}

func (f *orderField) check(val protoreflect.Value) error {
	if prevValue, value, ok := fieldprop.CheckOrder(f.fd, f.currValue, val, f.order); !ok {
		return xerrors.E2026(value, prevValue, f.order.String())
	}
	f.currValue = val
	return nil
}

// SourceLocation identifies the workbook and worksheet parsed by a sheet parser.
type SourceLocation struct {
	BookName  string
	SheetName string
}

// SheetParserExtInfo holds dependencies shared by extended sheet parsers.
type SheetParserExtInfo struct {
	InputDir           string
	SubdirRewrites     map[string]string
	PRFiles            *protoregistry.Files
	BookFormat         format.Format // workbook format
	DryRun             options.DryRun
	ErrorLimit         *options.ErrorLimitOption // error collection limits
	ReferredCache      *fieldprop.ReferredCache
	ImporterCache      *importer.Cache
	SheetParserMetrics *profile.SheetParserMetrics
}

// NewSheetParser creates a new sheet parser.
func NewSheetParser(ctx context.Context, protoPackage, locationName string, opts *tableaupb.WorksheetOptions) *sheetParser {
	return NewExtendedSheetParser(ctx, protoPackage, locationName, &tableaupb.WorkbookOptions{}, opts, nil, SourceLocation{})
}

// NewExtendedSheetParser creates a new sheet parser with extended info.
func NewExtendedSheetParser(
	ctx context.Context, protoPackage, locationName string,
	bookOpts *tableaupb.WorkbookOptions,
	sheetOpts *tableaupb.WorksheetOptions,
	extInfo *SheetParserExtInfo,
	source SourceLocation,
) *sheetParser {
	if extInfo != nil && extInfo.ReferredCache == nil {
		extInfo.ReferredCache = fieldprop.NewReferredCache()
	}
	sp := &sheetParser{
		ProtoPackage: protoPackage,
		LocationName: locationName,
		source:       source,
		ctx:          ctx,
		bookOpts:     bookOpts,
		sheetOpts:    sheetOpts,
		extInfo:      extInfo,
		// Default capacity 1 is sufficient for protogen/load (fail-fast on first error).
		// confgen overwrites it with a larger capacity for multi-error collection across sheets.
		sheetCollector: xerrors.NewCollector(1),
		fields:         map[protoreflect.FieldDescriptor]*Field{},
	}
	sp.reset()
	return sp
}

// reset resets the runtime data of sheet parser for reuse
func (p *sheetParser) reset() {
	p.cards = map[string]*cardInfo{}
	p.keyOrders = nil
}

// GetSep returns sheet-level separator.
func (p *sheetParser) GetSep() string {
	// sheet-level
	if p.sheetOpts.Sep != "" {
		return p.sheetOpts.Sep
	}
	// book-level
	if p.bookOpts.Sep != "" {
		return p.bookOpts.Sep
	}
	// default
	return options.DefaultSep
}

// GetSubsep returns sheet-level subseparator.
func (p *sheetParser) GetSubsep() string {
	// sheet-level
	if p.sheetOpts.Subsep != "" {
		return p.sheetOpts.Subsep
	}
	// book-level
	if p.bookOpts.Subsep != "" {
		return p.bookOpts.Subsep
	}
	// default
	return options.DefaultSubsep
}

// GetVersionPattern returns the default version pattern for the sheet.
func (p *sheetParser) GetVersionPattern() string {
	// sheet-level
	if pattern := p.sheetOpts.GetVersionPattern(); pattern != "" {
		return pattern
	}
	// book-level
	if pattern := p.bookOpts.GetVersionPattern(); pattern != "" {
		return pattern
	}
	// default
	return options.DefaultVersionPattern
}

// GetBookFormat returns workbook format related to this sheet.
func (p *sheetParser) GetBookFormat() format.Format {
	if p.extInfo == nil {
		return format.UnknownFormat
	}
	return p.extInfo.BookFormat
}

// IsTable checks whether the sheet format is a table sheet.
func (p *sheetParser) IsTable() bool {
	return p.GetBookFormat() == format.Excel || p.GetBookFormat() == format.CSV
}

// IsFieldOptional returns whether this field is optional (field name existence).
//   - table formats (Excel/CSV): field's column can be absent.
//   - document formats (XML/YAML): field's name can be absent.
func (p *sheetParser) IsFieldOptional(field *Field) bool {
	return p.sheetOpts.GetOptional() || field.opts.GetProp().GetOptional()
}

func (p *sheetParser) Parse(protomsg proto.Message, sheet *book.Sheet) (err error) {
	defer func() {
		p.reset()
		if err != nil {
			err = xerrors.WrapKV(err, xerrors.KeyModule, xerrors.ModuleConf)
		}
	}()
	if sheet.Document != nil {
		docParser := &documentParser{sheetParser: p}
		return docParser.Parse(protomsg, sheet)
	}
	tableParser := &tableParser{sheetParser: p}
	return tableParser.Parse(protomsg, sheet)
}

func (p *sheetParser) parseIncellMap(field *Field, reflectMap protoreflect.Map, cellData string) (err error) {
	// keyFd := field.fd.MapKey()
	valueFd := field.fd.MapValue()
	if valueFd.Kind() != protoreflect.MessageKind {
		return p.parseIncellMapWithSimpleKV(field, reflectMap, cellData)
	}

	if !types.CheckMessageWithOnlyKVFields(valueFd.Message()) {
		return xerrors.Newf("map value type is not KV struct, and is not supported")
	}
	return p.parseIncellMapWithValueAsSimpleKVMessage(field, reflectMap, cellData)
}

// parseIncellMapWithSimpleKV parses simple incell map with key as scalar type and value as scalar or enum type.
// For example:
//   - map<int32, int32>
//   - map<int32, EnumType>
func (p *sheetParser) parseIncellMapWithSimpleKV(field *Field, reflectMap protoreflect.Map, cellData string) (err error) {
	if cellData == "" {
		// check presence
		return fieldprop.CheckPresence(field.opts.Prop, false)
	}
	// If s does not contain sep and sep is not empty, Split returns a
	// slice of length 1 whose only element is s.
	keyFd := field.fd.MapKey()
	valueFd := field.fd.MapValue()
	splits := strings.Split(cellData, field.sep)
	size := len(splits)
	for i := 0; i < size; i++ {
		kv := strings.SplitN(splits[i], field.subsep, 2)
		if len(kv) == 1 {
			// If value is not set, then treated it as default empty string.
			kv = append(kv, "")
		}
		key, value := kv[0], kv[1]

		fieldValue, keyPresent, err := p.parseFieldValue(keyFd, key, field.opts.Prop)
		if err != nil {
			return err
		}

		newMapKey := fieldValue.MapKey()
		if reflectMap.Has(newMapKey) {
			// incell map key must be unique
			return xerrors.WrapKV(xerrors.E2005(key))
		}
		// Currently, we cannot check scalar map value, so do not input field.opts.Prop.
		fieldValue, valuePresent, err := p.parseFieldValue(valueFd, value, nil)
		if err != nil {
			return err
		}
		newMapValue := fieldValue

		if !keyPresent && !valuePresent {
			// key and value are both not present.
			// TODO: check the remaining keys all not present, otherwise report error!
			break
		}
		reflectMap.Set(newMapKey, newMapValue)
	}
	return nil
}

// parseIncellMapWithValueAsSimpleKVMessage parses simple incell map with key as scalar or enum type
// and value as simple message with only key and value fields. For example:
//
//	enum FruitType {
//		FRUIT_TYPE_UNKNOWN = 0 [(tableau.evalue).name = "Unknown"];
//		FRUIT_TYPE_APPLE   = 1 [(tableau.evalue).name = "Apple"];
//		FRUIT_TYPE_ORANGE  = 2 [(tableau.evalue).name = "Orange"];
//		FRUIT_TYPE_BANANA  = 3 [(tableau.evalue).name = "Banana"];
//	}
//	enum FruitFlavor {
//		FRUIT_FLAVOR_UNKNOWN = 0 [(tableau.evalue).name = "Unknown"];
//		FRUIT_FLAVOR_FRAGRANT = 1 [(tableau.evalue).name = "Fragrant"];
//		FRUIT_FLAVOR_SOUR = 2 [(tableau.evalue).name = "Sour"];
//		FRUIT_FLAVOR_SWEET = 3 [(tableau.evalue).name = "Sweet"];
//	}
//
//	map<int32, Fruit> fruit_map = 1 [(tableau.field) = {name:"Fruit" key:"Key" layout:LAYOUT_INCELL}];
//	message Fruit {
//		FruitType key = 1 [(tableau.field) = {name:"Key"}];
//		int64 value = 2 [(tableau.field) = {name:"Value"}];
//	}
//
//	map<int32, Item> item_map = 3 [(tableau.field) = {name:"Item" key:"Key" layout:LAYOUT_INCELL}];
//	message Item {
//		FruitType key = 1 [(tableau.field) = {name:"Key"}];
//		FruitFlavor value = 2 [(tableau.field) = {name:"Value"}];
//	}
func (p *sheetParser) parseIncellMapWithValueAsSimpleKVMessage(field *Field, reflectMap protoreflect.Map, cellData string) (err error) {
	if cellData == "" {
		// check presence
		return fieldprop.CheckPresence(field.opts.Prop, false)
	}
	// If s does not contain sep and sep is not empty, Split returns a
	// slice of length 1 whose only element is s.
	splits := strings.Split(cellData, field.sep)
	size := len(splits)
	for i := 0; i < size; i++ {
		mapItemData := splits[i]
		kv := strings.SplitN(mapItemData, field.subsep, 2)
		if len(kv) == 1 {
			// If value is not set, then treated it as default empty string.
			kv = append(kv, "")
		}
		keyData := kv[0]

		newMapKey, keyPresent, err := p.parseMapKey(field, keyData)
		if err != nil {
			return err
		}
		if reflectMap.Has(newMapKey) {
			// incell map key must be unique
			return xerrors.WrapKV(xerrors.E2005(keyData))
		}

		newMapValue := reflectMap.NewValue()
		valuePresent, err := p.parseIncellStruct(field, newMapValue, mapItemData, field.subsep)
		if err != nil {
			return err
		}

		if !keyPresent && !valuePresent {
			// key and value are both not present.
			// TODO: check the remaining keys all not present, otherwise report error!
			break
		}
		reflectMap.Set(newMapKey, newMapValue)
	}
	return nil
}

func (p *sheetParser) parseMapKey(field *Field, cellData string) (mapKey protoreflect.MapKey, present bool, err error) {
	if field.keyFD == nil {
		md := field.fd.MapValue().Message()
		for i := 0; i < md.Fields().Len(); i++ {
			fd := md.Fields().Get(i)
			fdOpts := fd.Options().(*descriptorpb.FieldOptions)
			if fdOpts != nil {
				tableauFieldOpts := proto.GetExtension(fdOpts, tableaupb.E_Field).(*tableaupb.FieldOptions)
				if tableauFieldOpts != nil && tableauFieldOpts.Name == field.opts.Key {
					field.keyFD = fd
					break
				}
			}
		}
	}
	if field.keyFD == nil {
		return mapKey, false, xerrors.Newf("opts.Key %s not found in map value-type definition", field.opts.Key)
	}
	var fieldValue protoreflect.Value
	if field.keyFD.Kind() == protoreflect.EnumKind {
		fieldValue, present, err = p.parseFieldValue(field.keyFD, cellData, field.opts.Prop)
		if err != nil {
			return mapKey, false, err
		}
		v := protoreflect.ValueOfInt32(int32(fieldValue.Enum()))
		mapKey = v.MapKey()
	} else {
		fieldValue, present, err = p.parseFieldValue(field.keyFD, cellData, field.opts.Prop)
		if err != nil {
			return mapKey, false, xerrors.WrapKV(err)
		}
		mapKey = fieldValue.MapKey()
	}
	return mapKey, present, nil
}

func (p *sheetParser) checkMapKeyUnique(field *Field, keyData string) error {
	return p.checkKeyUnique(field.fd.MapValue().Message(), field.opts, keyData)
}

func (p *sheetParser) checkListKeyUnique(field *Field, keyData string) error {
	return p.checkKeyUnique(field.fd.Message(), field.opts, keyData)
}

func (p *sheetParser) checkKeyUnique(md protoreflect.MessageDescriptor, fdOpts *tableaupb.FieldOptions, keyData string) error {
	fd := p.findFieldByName(md, fdOpts.Key)
	if fd == nil {
		return xerrors.Newf("key field not found in proto definition: %s", fdOpts.Key)
	}
	keyField := p.parseFieldDescriptor(fd)
	if fieldprop.RequireUnique(keyField.opts.Prop) ||
		(!fieldprop.HasUnique(keyField.opts.Prop) && p.deduceKeyUnique(fdOpts.Layout, md)) {
		return xerrors.E2005(keyData)
	}
	return nil
}

// deduceKeyUnique deduces whether the Map/KeyedList key is unique or not.
//
// # Document sheet
//
// Key must be unique.
//
// # Table sheet
//
// By default, the key should be unique. However, in order to aggregate
// sub-field (map or list) with cardinality, the key can be duplicate.
//
// It should be deduced to be unique if nesting hierarchy is like:
//   - Map/KeyedList layout is incell.
//   - Map/KeyedList nesting map or list with different layout (vertical or horizontal).
//   - Map/KeyedList nesting no map or list.
func (p *sheetParser) deduceKeyUnique(fieldLayout tableaupb.Layout, md protoreflect.MessageDescriptor) bool {
	if !p.IsTable() {
		return true
	}
	layout := parseTableMapLayout(fieldLayout)
	if layout == tableaupb.Layout_LAYOUT_INCELL {
		// incell layout must be unique
		return true
	}
	for i := 0; i < md.Fields().Len(); i++ {
		fd := md.Fields().Get(i)
		if fd.IsMap() || fd.IsList() {
			childField := p.parseFieldDescriptor(fd)
			childLayout := parseTableMapLayout(childField.opts.Layout)
			if childLayout == layout {
				// same layout (vertical/horizontal), the key can be duplicate
				// to aggregate sub-field (map or list) with cardinality.
				return false
			}
		}
	}
	return true
}

func (p *sheetParser) checkMapKeySequence(field *Field, reflectMap protoreflect.Map, keyData string, merged bool) error {
	return p.checkKeySequence(field.fd.MapValue().Message(), field.opts, keyData, int64(reflectMap.Len()), merged)
}

func (p *sheetParser) checkListKeySequence(field *Field, reflectList protoreflect.List, keyData string, merged bool) error {
	return p.checkKeySequence(field.fd.Message(), field.opts, keyData, int64(reflectList.Len()), merged)
}

func (p *sheetParser) checkKeySequence(md protoreflect.MessageDescriptor, fdOpts *tableaupb.FieldOptions, keyData string, valueCount int64, merged bool) error {
	fd := p.findFieldByName(md, fdOpts.Key)
	if fd == nil {
		return xerrors.Newf("key field not found in proto definition: %s", fdOpts.Key)
	}
	keyField := p.parseFieldDescriptor(fd)
	if !fieldprop.RequireSequence(keyField.opts.Prop) {
		// do not require sequence
		return nil
	}
	seq := keyField.opts.Prop.GetSequence()
	val, err := strconv.ParseInt(keyData, 10, 64)
	if err != nil {
		return xerrors.Wrapf(err, "failed to parse integer: %q", keyData)
	}
	if merged && val == seq+valueCount-1 {
		return nil
	}
	if !merged && val == seq+valueCount {
		return nil
	}
	return xerrors.E2003(keyData, keyField.opts.Prop.GetSequence())
}

func (p *sheetParser) checkMapKeyOrder(field *Field, cardPrefix string, key protoreflect.MapKey) error {
	val := key.Value()
	if field.keyFD.Kind() == protoreflect.EnumKind {
		// parseMapKey stores enum keys as int32 in the protobuf map.
		val = protoreflect.ValueOfEnum(protoreflect.EnumNumber(key.Int()))
	}
	return p.checkKeyOrder(field.keyFD, cardPrefix, val)
}

func (p *sheetParser) checkKeyOrder(fd protoreflect.FieldDescriptor, cardPrefix string, key protoreflect.Value) error {
	order := p.keyOrders[cardPrefix]
	if order == nil {
		prop := p.parseFieldDescriptor(fd).opts.GetProp()
		if !fieldprop.RequireOrder(prop) {
			return nil
		}
		if p.keyOrders == nil {
			p.keyOrders = make(map[string]*orderField)
		}
		order = &orderField{fd: fd, order: prop.GetOrder()}
		p.keyOrders[cardPrefix] = order
	}
	return order.check(key)
}

// checkListElement validates a new element. Merged rows check the key before parsing.
func (p *sheetParser) checkListElement(field *Field, cardPrefix string, elem protoreflect.Value) (string, error) {
	if fd := findKeyFieldDescriptor(p.ctx, field.fd, field.opts.GetKey()); fd != nil {
		if err := p.checkKeyOrder(fd, cardPrefix, elem.Message().Get(fd)); err != nil {
			return field.opts.Key, err
		}
	}
	return p.checkSubFieldProp(field, cardPrefix, elem)
}

// checkSubFieldProp checks uniqueness, sequence and order for non-key fields
// of a map value or list element. On error it returns the offending field name.
//
// # Performance improvement
//
//  1. parse sub fields metadata only once, and cache it for later use.
//  2. cache the field's values in map to speed up checking.
func (p *sheetParser) checkSubFieldProp(field *Field, cardPrefix string, newValue protoreflect.Value) (string, error) {
	if field.fd.IsMap() {
		if field.fd.MapValue().Kind() != protoreflect.MessageKind || xproto.IsUnionField(field.fd.MapValue()) {
			// no need to check
			return "", nil
		}
	} else if field.fd.IsList() {
		if field.fd.Kind() != protoreflect.MessageKind || xproto.IsUnionField(field.fd) {
			// no need to check
			return "", nil
		}
	} else {
		return "", xerrors.Newf("field %s is not map or list", field.fd.FullName())
	}
	info := p.cards[cardPrefix]
	if info == nil {
		// parse sub fields metadata only once, and cache it for later use
		md := newValue.Message().Descriptor()
		info = &cardInfo{
			uniqueFields:   map[string]*uniqueField{},
			sequenceFields: map[string]*sequenceField{},
			orderFields:    map[string]*orderField{},
		}
		for i := 0; i < md.Fields().Len(); i++ {
			fd := md.Fields().Get(i)
			subField := p.parseFieldDescriptor(fd).inheritParentFieldProp(field)
			name := subField.opts.GetName()
			if name == field.opts.GetKey() {
				// Key properties are checked separately.
				continue
			}
			prop := subField.opts.GetProp()
			if fieldprop.RequireUnique(prop) {
				info.uniqueFields[name] = &uniqueField{
					fd:       subField.fd,
					values:   map[string]bool{},
					optional: p.IsFieldOptional(subField),
				}
			}
			if fieldprop.RequireSequence(prop) {
				info.sequenceFields[name] = &sequenceField{
					fd:       subField.fd,
					sequence: prop.GetSequence(),
				}
			}
			if fieldprop.RequireOrder(prop) {
				info.orderFields[name] = &orderField{
					fd:    subField.fd,
					order: prop.GetOrder(),
				}
			}
		}
		p.cards[cardPrefix] = info
	}
	for name, field := range info.uniqueFields {
		if field.optional && !newValue.Message().Has(field.fd) {
			// ignore optional fields with default value
			continue
		}
		valStr := newValue.Message().Get(field.fd).String()
		if field.values[valStr] {
			return name, xerrors.E2022(string(field.fd.Name()), valStr)
		}
		// add new unique value
		field.values[valStr] = true
	}
	for name, field := range info.sequenceFields {
		valStr := newValue.Message().Get(field.fd).String()
		val, err := strconv.ParseInt(newValue.Message().Get(field.fd).String(), 10, 64)
		if err != nil {
			return "", xerrors.Wrapf(err, "failed to parse integer: %q", valStr)
		}
		if val != field.sequence+field.valueCount {
			return name, xerrors.E2003(valStr, field.sequence)
		}
		// increase value count in sequence
		field.valueCount++
	}
	for name, field := range info.orderFields {
		if err := field.check(newValue.Message().Get(field.fd)); err != nil {
			return name, err
		}
	}
	return "", nil
}

func (p *sheetParser) parseIncellList(field *Field, list protoreflect.List, cardPrefix string, elemData string) error {
	if elemData == "" {
		if err := fieldprop.CheckPresence(field.opts.Prop, false); err != nil {
			return err
		}
		return nil
	}
	elemDataList := strings.Split(elemData, field.sep)
	sep := field.subsep
	fd := field.fd
	fdopts := field.opts
	var firstNonePresentIndex int
	for i, elem := range elemDataList {
		var (
			elemValue   protoreflect.Value
			elemPresent bool
			err         error
		)
		if fd.Kind() == protoreflect.MessageKind && !types.IsWellKnownMessage(fd.Message().FullName()) {
			elemValue = list.NewElement()
			elemPresent, err = p.parseIncellStruct(field, elemValue, elem, sep)
		} else {
			elemValue, elemPresent, err = p.parseFieldValue(fd, elem, fdopts.Prop)
		}
		if err != nil {
			return err
		}
		if firstNonePresentIndex != 0 {
			// Check that no empty elements are existed in begin or middle.
			// Guarantee all the remaining elements are not present,
			// otherwise report error!
			if elemPresent {
				return xerrors.E2016(firstNonePresentIndex, i+1)
			}
			continue
		}
		if !elemPresent {
			firstNonePresentIndex = i
			continue
		}
		if fdopts.GetKey() != "" {
			// check duplicate elems for keyed-list:
			//   - scalar/enum keyed-list: element itself is the key, compare elements directly.
			//   - message keyed-list: compare only the key sub-field on each element.
			keyFd := findKeyFieldDescriptor(p.ctx, fd, fdopts.GetKey())
			for j := range list.Len() {
				elemVal := list.Get(j)
				var dup bool
				if keyFd != nil {
					dup = elemVal.Message().Get(keyFd).Equal(elemValue.Message().Get(keyFd))
				} else {
					dup = elemVal.Equal(elemValue)
				}
				if dup {
					return xerrors.WrapKV(xerrors.E2028(elemValue))
				}
			}
		}
		// In addition to the key-based dedup above, validate sub-field
		// props (unique / sequence / order) on the new element. For scalar or
		// non-message lists, checkListElement early-returns and is a no-op.
		_, err = p.checkListElement(field, cardPrefix, elemValue)
		if err != nil {
			return err
		}
		list.Append(elemValue)
	}
	return nil
}

func (p *sheetParser) parseIncellStruct(field *Field, structValue protoreflect.Value, cellData string, sep string) (present bool, err error) {
	if cellData == "" {
		// check presence
		return false, fieldprop.CheckPresence(field.opts.Prop, false)
	}
	switch field.opts.GetProp().GetForm() {
	case tableaupb.Form_FORM_TEXT:
		if err := prototext.Unmarshal([]byte(cellData), structValue.Message().Interface()); err != nil {
			return false, xerrors.Newf("unmarshal from text failed: %v", err)
		}
		return true, nil
	case tableaupb.Form_FORM_JSON:
		if err := protojson.Unmarshal([]byte(cellData), structValue.Message().Interface()); err != nil {
			return false, xerrors.Newf("unmarshal from JSON failed: %v", err)
		}
		return true, nil
	default:
		splits := strings.Split(cellData, sep)
		md := structValue.Message().Descriptor()
		expected := md.Fields().Len()
		if actual := len(splits); actual > expected {
			return false, xerrors.E2031(string(md.FullName()), cellData, expected, actual, sep)
		}
		for i := 0; i < md.Fields().Len() && i < len(splits); i++ {
			fd := md.Fields().Get(i)
			rawValue := splits[i]
			err := func() error {
				subField := p.parseFieldDescriptor(fd).inheritParentFieldProp(field)
				// log.Debugf("fd.FullName().Name(): ", fd.FullName().Name())
				if fd.IsList() {
					listValue := structValue.Message().Mutable(fd).List()
					for elem := range strings.SplitSeq(rawValue, field.subsep) {
						elemValue, elemPresent, err := p.parseFieldValue(fd, elem, subField.opts.Prop)
						if err != nil {
							return err
						}
						if elemPresent {
							present = true
							listValue.Append(elemValue)
						}
					}
					return nil
				}
				value, fieldPresent, err := p.parseFieldValue(fd, rawValue, subField.opts.Prop)
				if err != nil {
					return err
				}
				if fieldPresent {
					// The struct is treated as present as long as one field is present.
					present = true
					structValue.Message().Set(fd, value)
				}
				return nil
			}()
			if err != nil {
				return false, err
			}
		}
		return present, nil
	}
}

func (p *sheetParser) parseUnionMessageField(field *Field, msg protoreflect.Message, cardPrefix string, cellData string) error {
	if field.fd.IsMap() {
		// incell map
		fieldValue := msg.Mutable(field.fd)
		return p.parseIncellMap(field, fieldValue.Map(), cellData)
	} else if field.fd.IsList() {
		// incell list
		fieldValue := msg.Mutable(field.fd)
		return p.parseIncellList(field, fieldValue.List(), cardPrefix, cellData)
	} else if field.fd.Kind() == protoreflect.MessageKind {
		if types.IsWellKnownMessage(field.fd.Message().FullName()) {
			// well-known message
			fieldValue, present, err := p.parseFieldValue(field.fd, cellData, field.opts.Prop)
			if err != nil {
				return err
			}
			if present {
				msg.Set(field.fd, fieldValue)
			}
		} else {
			// incell struct
			fieldValue := msg.Mutable(field.fd)
			_, err := p.parseIncellStruct(field, fieldValue, cellData, field.sep)
			return err
		}
	} else {
		fieldValue, present, err := p.parseFieldValue(field.fd, cellData, field.opts.Prop)
		if err != nil {
			return err
		}
		if present {
			msg.Set(field.fd, fieldValue)
		}
	}
	return nil
}

func (p *sheetParser) parseIncellUnion(field *Field, structValue protoreflect.Value, cellData string) (present bool, err error) {
	if cellData == "" {
		return false, fieldprop.CheckPresence(field.opts.Prop, false)
	}
	form := field.opts.GetProp().GetForm()
	switch form {
	case tableaupb.Form_FORM_TEXT:
		if err := prototext.Unmarshal([]byte(cellData), structValue.Message().Interface()); err != nil {
			return false, xerrors.Newf("unmarshal from text failed: %v", err)
		}
		return true, nil
	case tableaupb.Form_FORM_JSON:
		if err := protojson.Unmarshal([]byte(cellData), structValue.Message().Interface()); err != nil {
			return false, xerrors.Newf("unmarshal from JSON failed: %v", err)
		}
		return true, nil
	default:
		return false, xerrors.Newf("illegal cell data form: %s", form.String())
	}
}

// parseFieldValue parses field value by [protoreflect.FieldDescriptor] and
// [tableaupb.FieldProp]. It can parse following basic types:
//   - Scalar types
//   - Enum types
//   - Well-known types
func (p *sheetParser) parseFieldValue(fd protoreflect.FieldDescriptor, rawValue string, fprop *tableaupb.FieldProp) (v protoreflect.Value, present bool, err error) {
	v, present, err = xproto.ParseFieldValue(fd, rawValue, p.LocationName, p.GetVersionPattern(), fprop)
	if err != nil {
		return v, present, err
	}

	if fprop != nil {
		// check presence
		if err := fieldprop.CheckPresence(fprop, present); err != nil {
			return v, present, err
		}
		// check range
		if err := fieldprop.CheckInRange(fprop, fd.Kind(), v, present); err != nil {
			return v, present, err
		}
		// check refer
		// NOTE: if use NewSheetParser, sp.extInfo is nil, which means SheetParserExtInfo is not provided.
		if fprop.Refer != "" && p.extInfo != nil {
			input := &fieldprop.Input{
				ProtoPackage:    p.ProtoPackage,
				InputDir:        p.extInfo.InputDir,
				SourceBookName:  p.source.BookName,
				SourceSheetName: p.source.SheetName,
				SubdirRewrites:  p.extInfo.SubdirRewrites,
				PRFiles:         p.extInfo.PRFiles,
				ImporterCache:   p.extInfo.ImporterCache,
				Present:         present,
			}
			if err := p.extInfo.ReferredCache.CheckRefer(p.ctx, fprop, rawValue, input); err != nil {
				return v, present, err
			}
		}
	}

	return v, present, err
}

func (p *sheetParser) findFieldByName(md protoreflect.MessageDescriptor, name string) protoreflect.FieldDescriptor {
	for i := 0; i < md.Fields().Len(); i++ {
		fd := md.Fields().Get(i)
		field := p.parseFieldDescriptor(fd)
		if field.opts.Name == name {
			return fd
		}
	}
	return nil
}

// ParseFileOptions parse the options of a protobuf definition file.
func ParseFileOptions(fd protoreflect.FileDescriptor) (string, *tableaupb.WorkbookOptions) {
	opts := fd.Options().(*descriptorpb.FileOptions)
	protofile := string(fd.FullName())
	workbook := proto.GetExtension(opts, tableaupb.E_Workbook).(*tableaupb.WorkbookOptions)
	return protofile, workbook
}

// ParseMessageOptions parse the options of a protobuf message.
func ParseMessageOptions(md protoreflect.MessageDescriptor) (string, *tableaupb.WorksheetOptions) {
	opts := md.Options().(*descriptorpb.MessageOptions)
	wsOpts := proto.GetExtension(opts, tableaupb.E_Worksheet).(*tableaupb.WorksheetOptions)
	// log.Debugf("msg: %v, wsOpts: %+v", md.Name(), wsOpts)
	return string(md.Name()), wsOpts
}
