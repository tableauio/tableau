package protogen

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate"
	"github.com/emirpasic/gods/sets/treeset"
	"github.com/tableauio/tableau/internal/printer"
	"github.com/tableauio/tableau/internal/strcase"
	"github.com/tableauio/tableau/internal/types"
	"github.com/tableauio/tableau/internal/x/xerrors"
	"github.com/tableauio/tableau/internal/x/xproto"
	"github.com/tableauio/tableau/internal/x/xproto/protoc"
	"github.com/tableauio/tableau/log"
	"github.com/tableauio/tableau/proto/tableaupb"
	"github.com/tableauio/tableau/proto/tableaupb/internalpb"
	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type bookExporter struct {
	ProtoPackage     string
	Edition          string
	ProtoFileOptions map[string]string
	OutputDir        string
	FilenameSuffix   string
	wb               *internalpb.Workbook

	gen *Generator
	ctx context.Context

	messagerPatternRegexp *regexp.Regexp

	// unionShardFiles are union shard proto files (empty if union_shard_size is 0).
	unionShardFiles []*unionShardFile
}

// unionShardFile is one generated union shard proto.
type unionShardFile struct {
	ImportPath string // relative path; also used as `import`
	Printer    *printer.Printer
	Imports    map[string]bool
}

func newBookExporter(protoPackage string, edition string, protoFileOptions map[string]string, outputDir, filenameSuffix string, wb *internalpb.Workbook, gen *Generator) *bookExporter {
	return &bookExporter{
		ProtoPackage:          protoPackage,
		Edition:               edition,
		ProtoFileOptions:      protoFileOptions,
		OutputDir:             outputDir,
		FilenameSuffix:        filenameSuffix,
		wb:                    wb,
		gen:                   gen,
		messagerPatternRegexp: regexp.MustCompile(gen.InputOpt.MessagerPattern),
	}
}

func (x *bookExporter) GetProtoFilePath() string {
	return genProtoFilePath(x.wb.GetName(), x.FilenameSuffix)
}

func (x *bookExporter) export(ctx context.Context) error {
	x.ctx = ctx
	set := protoHeaderImports(x.ProtoFileOptions)

	p3 := printer.New()
	for i, ws := range x.wb.Worksheets {
		se := &sheetExporter{
			be:             x,
			ws:             ws,
			p:              p3,
			isLastSheet:    i == len(x.wb.Worksheets)-1,
			typeInfos:      x.gen.typeInfos,
			nestedMessages: make(map[string]*internalpb.Field),
			Imports:        make(map[string]bool),
		}
		if err := se.export(); err != nil {
			return xerrors.WrapKV(err, xerrors.KeySheetName, ws.Name)
		}
		for key := range se.Imports {
			set.Add(key)
		}
	}

	for _, shardFile := range x.unionShardFiles {
		set.Add(shardFile.ImportPath)
	}

	header := printer.New()
	x.writeProtoHeader(header, set, x.gen.defaultsProtoImport)
	x.writeWorkbookOptions(header)

	relPath := x.GetProtoFilePath()
	path := filepath.Join(x.OutputDir, relPath)
	log.Infof("%15s: %s", "generated proto", relPath)

	// Register every output before writing so conflicts cannot leave partial
	// output behind.
	bookPath := x.wb.GetOptions().GetName()
	if err := x.gen.output.reservePath(path, bookPath); err != nil {
		return xerrors.WrapKV(err)
	}
	for _, shardFile := range x.unionShardFiles {
		shardPath := filepath.Join(x.OutputDir, shardFile.ImportPath)
		if err := x.gen.output.reservePath(shardPath, bookPath); err != nil {
			return xerrors.WrapKV(err)
		}
	}

	if err := x.gen.output.stageFile(path, header.Bytes(), p3.Bytes()); err != nil {
		return err
	}
	for _, shardFile := range x.unionShardFiles {
		if err := x.writeUnionShardFile(shardFile); err != nil {
			return err
		}
		log.Infof("%15s: %s", "generated proto", shardFile.ImportPath)
	}

	return nil
}

// writeProtoHeader writes syntax/edition, package, imports, and file options.
func (x *bookExporter) writeProtoHeader(p *printer.Printer, imports *treeset.Set, defaultsProtoImport string) {
	p.P(generatedFileHeaderPrefix, " (protogen v", Version, "). DO NOT EDIT.")
	p.P("// clang-format off")
	p.P("")
	if x.Edition != "" {
		p.P(`edition = "`, x.Edition, `";`)
	} else {
		p.P(`syntax = "proto3";`)
	}
	p.P("")
	p.P("package ", x.ProtoPackage, ";")
	p.P("")

	for _, key := range imports.Values() {
		p.P(`import "`, key, `";`)
	}
	if defaultsProtoImport != "" {
		// Confgen and Load read the defaults from this import through reflection.
		p.P(`import "`, defaultsProtoImport, `";`)
	}
	p.P("")
	// sort keys alphabetically
	keys := make([]string, 0, len(x.ProtoFileOptions))
	for k := range x.ProtoFileOptions {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		p.P(`option `, k, ` = `, x.ProtoFileOptions[k], `;`)
	}
}

func (x *bookExporter) writeUnionShardFile(shardFile *unionShardFile) error {
	header := printer.New()
	importSet := treeset.NewWithStringComparator()
	for imp := range shardFile.Imports {
		importSet.Add(imp)
	}
	x.writeProtoHeader(header, importSet, x.gen.defaultsProtoImport)
	x.writeWorkbookOptions(header)
	return x.gen.output.stageFile(filepath.Join(x.OutputDir, shardFile.ImportPath), header.Bytes(), shardFile.Printer.Bytes())
}

func (x *bookExporter) writeWorkbookOptions(p *printer.Printer) {
	p.P("option (tableau.workbook) = {", x.marshalToText(x.wb.Options), "};")
	if path := x.gen.defaultsProtoImport; path != "" {
		// The expanded Any syntax makes protoc resolve a type from the import.
		defaultsType := x.ProtoPackage + "." + defaultsProtoMessageName(path)
		p.P("option (tableau.workbook).defaults_ref = {[type.googleapis.com/", defaultsType, "]: {}};")
	}
	p.P("")
}

func defaultsProtoMessageName(importPath string) string {
	// Different output filename suffixes can share a protobuf package.
	digest := sha256.Sum256([]byte(importPath))
	return fmt.Sprintf("TableauDefaults_%x", digest[:8])
}

func protoHeaderImports(fileOptions map[string]string) *treeset.Set {
	imports := treeset.NewWithStringComparator()
	imports.Add(tableauProtoPath)
	for key := range fileOptions {
		switch {
		case strings.Contains(key, "features.(pb.go)"):
			imports.Add("google/protobuf/go_features.proto")
		case strings.Contains(key, "features.(pb.cpp)"):
			imports.Add("google/protobuf/cpp_features.proto")
		case strings.Contains(key, "features.(pb.java)"):
			imports.Add("google/protobuf/java_features.proto")
		}
	}
	return imports
}

func (gen *Generator) stageDefaultsProto() error {
	gen.defaultsProtoImport = ""
	gen.confgenOptions = nil
	header := gen.InputOpt.Header
	if header == nil {
		// Selected generation leaves the existing defaults available to
		// previously generated workbooks that still import them.
		return nil
	}
	confgenOptions := &tableaupb.ConfgenOptions{
		Namerow:        header.NameRow,
		Typerow:        header.TypeRow,
		Noterow:        header.NoteRow,
		Datarow:        header.DataRow,
		Nameline:       header.NameLine,
		Typeline:       header.TypeLine,
		Noteline:       header.NoteLine,
		Sep:            header.Sep,
		Subsep:         header.Subsep,
		VersionPattern: header.VersionPattern,
	}
	filename := protoc.DefaultsProtoFilename(gen.ProtoPackage, gen.OutputOpt.FilenameSuffix)
	path := filepath.Join(gen.output.outputDir, filename)

	const configDeclaration = "option (tableau.confgen) = {"
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return xerrors.WrapKV(err)
	}
	existingConfig := strings.HasPrefix(string(data), generatedFileHeaderPrefix) &&
		strings.Contains(string(data), "\n"+configDeclaration)
	if err == nil && !existingConfig {
		return xerrors.Newf("shared proto config conflicts with existing file: %s", path)
	}

	if err := gen.output.reservePath(path, filename); err != nil {
		return err
	}
	exporter := &bookExporter{
		ProtoPackage:     gen.ProtoPackage,
		Edition:          gen.OutputOpt.Edition,
		ProtoFileOptions: gen.OutputOpt.FileOptions,
		gen:              gen,
	}
	p := printer.New()
	exporter.writeProtoHeader(p, protoHeaderImports(exporter.ProtoFileOptions), "")
	p.P(configDeclaration, exporter.marshalToText(confgenOptions), "};")
	p.P("")
	p.P("message ", defaultsProtoMessageName(filename), " {}")
	if err := gen.output.stageFile(path, p.Bytes()); err != nil {
		return err
	}
	gen.defaultsProtoImport = filename
	gen.confgenOptions = confgenOptions
	return nil
}

type sheetExporter struct {
	be          *bookExporter
	ws          *internalpb.Worksheet
	p           *printer.Printer
	isLastSheet bool
	typeInfos   *xproto.TypeInfos

	Imports        map[string]bool              // import name -> defined
	nestedMessages map[string]*internalpb.Field // top message scoped type name -> field
}

func (x *sheetExporter) export() error {
	mode := x.ws.GetOptions().GetMode()
	switch x.ws.Options.Mode {
	case tableaupb.Mode_MODE_DEFAULT:
		return x.exportMessager()
	case tableaupb.Mode_MODE_ENUM_TYPE, tableaupb.Mode_MODE_ENUM_TYPE_MULTI:
		return x.exportEnum()
	case tableaupb.Mode_MODE_STRUCT_TYPE, tableaupb.Mode_MODE_STRUCT_TYPE_MULTI:
		return x.exportStruct()
	case tableaupb.Mode_MODE_UNION_TYPE, tableaupb.Mode_MODE_UNION_TYPE_MULTI:
		return x.exportUnion()
	default:
		return xerrors.Newf("unknown mode: %v", mode)
	}
}

func (x *sheetExporter) exportEnum() error {
	if x.ws.Note != "" {
		x.p.P("// ", x.ws.Note)
	}
	x.p.P("enum ", x.ws.Name, " {")
	opts := &tableaupb.EnumOptions{Name: x.ws.GetOptions().GetName(), Note: x.ws.Note}
	x.p.P("  option (tableau.etype) = {", x.be.marshalToText(opts), "};")
	x.p.P("")
	// generate the enum value fields
	for i, field := range x.ws.Fields {
		if i == 0 && field.Number != 0 {
			ename := strcase.FromContext(x.be.gen.ctx).ToScreamingSnake(x.ws.Name) + "_INVALID"
			x.p.P("  ", ename, " = 0;")
		}
		if field.Number == 0 && i != 0 {
			return xerrors.Newf("zero enum value must be the first one, but found at enum value row: %d", i+1)
		}
		note := ""
		if field.Alias != "" {
			note = " // " + field.Alias
		}
		x.p.P("  ", strings.TrimSpace(field.Name), " = ", field.Number, ` [(tableau.evalue).name = "`, strings.TrimSpace(field.Alias), `"];`, note)
	}
	x.p.P("}")
	if !x.isLastSheet {
		x.p.P("")
	}
	return nil
}

func (x *sheetExporter) exportStruct() error {
	validateMessage := x.ws.GetOptions().GetValidate()
	if validateMessage != "" {
		// clear validate in options, so it won't be exported as raw string into the generated proto file,
		// but instead be exported as (buf.validate.message) option.
		x.ws.Options.Validate = ""
	}
	x.p.P("message ", x.ws.Name, " {")
	opts := &tableaupb.StructOptions{Name: x.ws.GetOptions().GetName(), Note: x.ws.Note}
	x.p.P("  option (tableau.struct) = {", x.be.marshalToText(opts), "};")
	if validateMessage != "" {
		rules := &validate.MessageRules{}
		if err := x.be.unmarshalFromText(rules, validateMessage); err != nil {
			return err
		}
		x.addMessageExtensionImports(rules.ProtoReflect())
		x.p.P("  option (buf.validate.message) = {", x.be.marshalToText(rules), "};")
	}
	x.p.P("")

	oldMD := x.findMDFromGeneratedProtos(x.ws.Name)
	reserved := x.assignFieldNumbers(x.ws.Fields, oldMD)
	x.printReserved(1, reserved)
	// generate the fields
	depth := 1
	for _, field := range x.ws.Fields {
		var fd protoreflect.FieldDescriptor
		if oldMD != nil {
			fd = oldMD.Fields().ByNumber(protoreflect.FieldNumber(field.GetNumber()))
		}
		if err := x.exportField(depth, field, x.ws.Name, fd); err != nil {
			return err
		}
	}
	x.p.P("}")
	if !x.isLastSheet {
		x.p.P("")
	}
	return nil
}

// unionSubMessage is a union oneof variant with a message body.
type unionSubMessage struct {
	field *internalpb.Field
	typ   string // type name without parent prefix
}

func unionSubMessageType(unionName, subType string) string {
	return unionName + subType
}

func collectUnionSubMessages(fields []*internalpb.Field) ([]unionSubMessage, map[string]bool) {
	var subMessages []unionSubMessage
	shardTypes := make(map[string]bool)
	for _, field := range fields {
		if len(field.Fields) == 0 {
			continue
		}
		typ := field.Name
		if field.Type != "" {
			typ = field.Type
		}
		subMessages = append(subMessages, unionSubMessage{field: field, typ: typ})
		shardTypes[typ] = true
	}
	return subMessages, shardTypes
}

func (x *sheetExporter) exportUnion() error {
	validateMessage := x.ws.GetOptions().GetValidate()
	if validateMessage != "" {
		// clear validate in options, so it won't be exported as raw string into the generated proto file,
		// but instead be exported as (buf.validate.message) option.
		x.ws.Options.Validate = ""
	}

	subMessages, shardTypes := collectUnionSubMessages(x.ws.Fields)
	shardSize := int(x.ws.GetOptions().GetUnionShardSize())
	shouldShard := shardSize > 0

	x.p.P("message ", x.ws.Name, " {")
	opts := &tableaupb.UnionOptions{Name: x.ws.GetOptions().GetName(), Note: x.ws.Note}
	x.p.P("  option (tableau.union) = {", x.be.marshalToText(opts), "};")
	if validateMessage != "" {
		rules := &validate.MessageRules{}
		if err := x.be.unmarshalFromText(rules, validateMessage); err != nil {
			return err
		}
		x.addMessageExtensionImports(rules.ProtoReflect())
		x.p.P("  option (buf.validate.message) = {", x.be.marshalToText(rules), "};")
	}
	x.p.P()

	typeOpts := &tableaupb.FieldOptions{Name: "Type"}
	x.p.P("  Type type = 9999 [(tableau.field) = {", x.be.marshalToText(typeOpts), "}];")
	x.p.P(`  oneof value {`)

	oneOfOpts := &tableaupb.OneofOptions{Note: x.ws.Note, Field: "Field"}
	x.p.P("    option (tableau.oneof) = {", x.be.marshalToText(oneOfOpts), "};")
	x.p.P()

	for _, field := range x.ws.Fields {
		// Skip enum value 0
		if field.Number == 0 {
			continue
		}
		ename := "TYPE_" + strcase.FromContext(x.be.gen.ctx).ToScreamingSnake(field.Name)
		typ := field.Name
		fullTypeName := field.FullType
		if fullTypeName != "" {
			typ = fullTypeName
		}
		// Add import for predefined types (e.g. protoconf.FruitType, protoconf.Item).
		if field.Predefined {
			if types.IsWellKnownMessage(fullTypeName) {
				importPath := types.GetWellKnownMessageImport(fullTypeName)
				x.Imports[importPath] = true
			} else if typeInfo := x.typeInfos.GetByFullName(protoreflect.FullName(fullTypeName)); typeInfo != nil &&
				typeInfo.ParentFilename != x.be.GetProtoFilePath() {
				x.Imports[typeInfo.ParentFilename] = true
			}
		}
		if len(field.Fields) == 0 && field.Type == "" {
			x.p.P("    // No field bound to enum value: ", ename, ".")
			continue
		}
		if shouldShard && shardTypes[typ] {
			typ = unionSubMessageType(x.ws.Name, typ)
		}
		x.p.P("    ", typ, " ", strcase.FromContext(x.be.gen.ctx).ToSnake(field.Name), " = ", field.Number, `; // Bound to enum value: `, ename, ".")
	}
	x.p.P(`  }`)
	x.p.P()

	// generate enum type
	x.p.P("  enum Type {")
	// Only emit TYPE_INVALID = 0 if no field has already claimed number 0.
	if !slices.ContainsFunc(x.ws.Fields, func(f *internalpb.Field) bool { return f.Number == 0 }) {
		x.p.P("    TYPE_INVALID = 0;")
	}
	for _, field := range x.ws.Fields {
		ename := "TYPE_" + strcase.FromContext(x.be.gen.ctx).ToScreamingSnake(field.Name)
		note := ""
		if field.Alias != "" {
			note = " // " + field.Alias
		}
		x.p.P("    ", ename, " = ", field.Number, ` [(tableau.evalue).name = "`, field.Alias, `"];`, note)
	}
	x.p.P("  }")

	if shouldShard {
		if err := x.exportUnionShards(subMessages, shardSize); err != nil {
			return err
		}
	} else {
		x.p.P()
		parentMD := x.findMDFromGeneratedProtos(x.ws.Name)
		for _, sm := range subMessages {
			x.p.P("  message ", sm.typ, " {")
			var oldMD protoreflect.MessageDescriptor
			if parentMD != nil {
				oldMD = parentMD.Messages().ByName(protoreflect.Name(sm.typ))
			}
			if err := x.exportUnionSubMessageBody(sm, oldMD, 2); err != nil {
				return err
			}
			x.p.P("  }")
		}
	}

	x.p.P("}")
	if !x.isLastSheet {
		x.p.P("")
	}
	return nil
}

// exportUnionShards writes sub-messages as top-level `<Union><SubType>` types
// in shard proto files imported by the main file.
func (x *sheetExporter) exportUnionShards(subMessages []unionSubMessage, shardSize int) error {
	mainPath := x.be.GetProtoFilePath()
	ext := filepath.Ext(mainPath)
	base := strings.TrimSuffix(filepath.Base(mainPath), ext)
	shardTag := strcase.FromContext(x.be.gen.ctx).ToSnake(x.ws.Name)
	numShards := (len(subMessages) + shardSize - 1) / shardSize

	for shardIdx := 0; shardIdx < numShards; shardIdx++ {
		start := shardIdx * shardSize
		end := min(start+shardSize, len(subMessages))
		shardMessages := subMessages[start:end]

		shardPrinter := printer.New()
		shardImports := map[string]bool{tableauProtoPath: true}
		for i, sm := range shardMessages {
			tempSe := &sheetExporter{
				be:             x.be,
				ws:             x.ws,
				p:              shardPrinter,
				isLastSheet:    true,
				typeInfos:      x.typeInfos,
				nestedMessages: make(map[string]*internalpb.Field),
				Imports:        make(map[string]bool),
			}
			shardPrinter.P("message ", unionSubMessageType(x.ws.Name, sm.typ), " {")
			oldMD := tempSe.findUnionSubMessageMD(x.ws.Name, sm.typ)
			if err := tempSe.exportUnionSubMessageBody(sm, oldMD, 1); err != nil {
				return err
			}
			shardPrinter.P("}")
			if i < len(shardMessages)-1 {
				shardPrinter.P("")
			}
			for imp := range tempSe.Imports {
				shardImports[imp] = true
			}
		}

		x.be.unionShardFiles = append(x.be.unionShardFiles, &unionShardFile{
			ImportPath: fmt.Sprintf("%s_%s_%d%s", base, shardTag, shardIdx+1, ext),
			Printer:    shardPrinter,
			Imports:    shardImports,
		})
	}
	return nil
}

func (x *sheetExporter) exportUnionSubMessageBody(sm unionSubMessage, oldMD protoreflect.MessageDescriptor, depth int) error {
	reserved := x.assignFieldNumbers(sm.field.Fields, oldMD)
	x.printReserved(depth, reserved)
	for _, field := range sm.field.Fields {
		var oldFD protoreflect.FieldDescriptor
		if oldMD != nil {
			oldFD = oldMD.Fields().ByNumber(protoreflect.FieldNumber(field.GetNumber()))
		}
		if err := x.exportField(depth, field, sm.field.Name, oldFD); err != nil {
			return err
		}
	}
	return nil
}

// findMDFromGeneratedProtos finds the MessageDescriptor in the generated proto
// files by message name. It returns nil if not found.
//
// NOTE: Even if the message is moved to another proto file, we still can find it
// in the generated proto files.
func (x *sheetExporter) findMDFromGeneratedProtos(name string) protoreflect.MessageDescriptor {
	if !x.be.gen.OutputOpt.PreserveFieldNumbers {
		return nil
	}
	fullName := protoreflect.FullName(x.be.ProtoPackage).Append(protoreflect.Name(name))
	descriptor, err := x.be.gen.getProtoRegistryFilesIncludingGenerated(x.be.ctx).FindDescriptorByName(fullName)
	if err != nil {
		return nil
	}
	return descriptor.(protoreflect.MessageDescriptor)
}

// findUnionSubMessageMD returns the previous descriptor for PreserveFieldNumbers:
// top-level `<Union><SubType>`, then nested `<Union>.<SubType>`.
func (x *sheetExporter) findUnionSubMessageMD(unionName, subType string) protoreflect.MessageDescriptor {
	if md := x.findMDFromGeneratedProtos(unionSubMessageType(unionName, subType)); md != nil {
		return md
	}
	if parentMD := x.findMDFromGeneratedProtos(unionName); parentMD != nil {
		return parentMD.Messages().ByName(protoreflect.Name(subType))
	}
	return nil
}

// assignFieldNumbers assigns the field numbers to the fields. It uses the old
// MD to preserve field numbers if provided, otherwise it assigns field numbers
// in sequence starting from 1.
//
// It also returns a sorted slice of field numbers that should be marked as
// "reserved" in the regenerated proto, in order to keep the wire format
// compatible across multiple regenerations. The returned reserved numbers
// include:
//  1. Pre-existing reserved ranges declared in oldMD (carried forward).
//  2. Field numbers that exist in oldMD but whose name no longer appears in
//     fields (i.e., fields deleted in this regeneration).
//  3. Gap numbers in [1, maxUsedNumber] that are missing from both oldMD's
//     active fields and oldMD's reserved ranges. Such gaps are most likely
//     left over by a previous tableau version that deleted a field without
//     reserving it; auto-reserving them defends future regenerations from
//     reusing those numbers.
//
// Newly-added fields are assigned numbers strictly greater than the highest
// number currently used by either an active field or a reserved entry, so
// that a new field never collides with a reserved number.
func (*sheetExporter) assignFieldNumbers(fields []*internalpb.Field, oldMD protoreflect.MessageDescriptor) []int32 {
	if oldMD == nil {
		fieldNumber := int32(1)
		for _, field := range fields {
			field.Number = fieldNumber
			fieldNumber++
		}
		return nil
	}

	// Collect all numbers used by oldMD: active fields plus reserved ranges.
	// usedNumbers tracks every number that may not be reused by a NEW field.
	// activeOldNumbers tracks numbers that were active fields in oldMD.
	usedNumbers := make(map[int32]bool)
	activeOldNumbers := make(map[int32]bool)
	oldFieldNameToNumber := make(map[string]int32)
	var maxUsedNumber int32

	for i := 0; i < oldMD.Fields().Len(); i++ {
		fd := oldMD.Fields().Get(i)
		num := int32(fd.Number())
		oldFieldNameToNumber[string(fd.Name())] = num
		activeOldNumbers[num] = true
		usedNumbers[num] = true
		if num > maxUsedNumber {
			maxUsedNumber = num
		}
	}

	// Pre-existing reserved ranges in oldMD must be preserved across
	// regenerations.
	preservedReserved := make(map[int32]bool)
	reservedRanges := oldMD.ReservedRanges()
	for i := 0; i < reservedRanges.Len(); i++ {
		r := reservedRanges.Get(i)
		// r is [start, end) where both are protoreflect.FieldNumber.
		for n := int32(r[0]); n < int32(r[1]); n++ {
			preservedReserved[n] = true
			usedNumbers[n] = true
			if n > maxUsedNumber {
				maxUsedNumber = n
			}
		}
	}

	newFieldNames := make(map[string]bool)
	for _, field := range fields {
		newFieldNames[field.Name] = true
	}

	// Compute the reserved set:
	//   1. Carry over pre-existing reserved entries.
	//   2. Reserve numbers of fields deleted in this regeneration.
	//   3. Auto-reserve gaps in [1, maxUsedNumber] not covered above and not
	//      occupied by surviving fields.
	reservedSet := make(map[int32]bool)
	for n := range preservedReserved {
		reservedSet[n] = true
	}
	for name, num := range oldFieldNameToNumber {
		if !newFieldNames[name] {
			reservedSet[num] = true
		}
	}
	for n := int32(1); n <= maxUsedNumber; n++ {
		if activeOldNumbers[n] || preservedReserved[n] {
			continue
		}
		// Gap detected: previously deleted-without-reserve. Auto-reserve it.
		reservedSet[n] = true
	}

	// Surviving fields with a stable old number are not reserved.
	for _, field := range fields {
		if num, ok := oldFieldNameToNumber[field.Name]; ok {
			delete(reservedSet, num)
		}
	}

	// Assign numbers: existing fields keep their old number; new fields get
	// the next number that is neither used nor reserved.
	maxFieldNumber := maxUsedNumber
	for _, field := range fields {
		if num, ok := oldFieldNameToNumber[field.Name]; ok {
			// for existing field, use the old field number.
			field.Number = num
		} else {
			// for new field, assign the next available field number that is
			// not already used (active or reserved).
			next := maxFieldNumber + 1
			for usedNumbers[next] || reservedSet[next] {
				next++
			}
			field.Number = next
			usedNumbers[next] = true
			maxFieldNumber = next
		}
	}

	if len(reservedSet) == 0 {
		return nil
	}
	reserved := make([]int32, 0, len(reservedSet))
	for n := range reservedSet {
		reserved = append(reserved, n)
	}
	slices.Sort(reserved)
	return reserved
}

// formatReservedNumbers formats a sorted slice of field numbers as a single
// proto "reserved" statement value, collapsing consecutive numbers into
// "start to end" ranges. For example, [2, 9] becomes "2, 9" and [2, 3, 4, 9]
// becomes "2 to 4, 9". Returns an empty string if reserved is empty.
func formatReservedNumbers(reserved []int32) string {
	if len(reserved) == 0 {
		return ""
	}
	var parts []string
	i := 0
	for i < len(reserved) {
		j := i
		for j+1 < len(reserved) && reserved[j+1] == reserved[j]+1 {
			j++
		}
		if j == i {
			parts = append(parts, fmt.Sprintf("%d", reserved[i]))
		} else {
			parts = append(parts, fmt.Sprintf("%d to %d", reserved[i], reserved[j]))
		}
		i = j + 1
	}
	return strings.Join(parts, ", ")
}

// printReserved emits a "reserved N1, N2 to N3, ...;" statement at the given
// indentation depth if reserved is non-empty.
func (x *sheetExporter) printReserved(depth int, reserved []int32) {
	if len(reserved) == 0 {
		return
	}
	x.p.P(printer.Indent(depth), "reserved ", formatReservedNumbers(reserved), ";")
}

// worksheetOptionsForProto omits generation-only fields such as union_shard_size.
func (x *sheetExporter) worksheetOptionsForProto() *tableaupb.WorksheetOptions {
	opts := x.ws.GetOptions()
	if opts.GetUnionShardSize() == 0 {
		return opts
	}
	cloned := proto.Clone(opts).(*tableaupb.WorksheetOptions)
	cloned.UnionShardSize = 0
	return cloned
}

func (x *sheetExporter) exportMessager() error {
	// log.Debugf("workbook: %s", x.ws.String())
	if x.be.messagerPatternRegexp != nil && !x.be.messagerPatternRegexp.MatchString(x.ws.Name) {
		return xerrors.Newf("messager %s does not match pattern %q", x.ws.Name, x.be.messagerPatternRegexp.String())
	}
	validateMessage := x.ws.GetOptions().GetValidate()
	if validateMessage != "" {
		// clear validate in options, so it won't be exported as raw string into the generated proto file,
		// but instead be exported as (buf.validate.message) option.
		x.ws.Options.Validate = ""
	}
	x.p.P("message ", x.ws.Name, " {")
	x.p.P("  option (tableau.worksheet) = {", x.be.marshalToText(x.worksheetOptionsForProto()), "};")
	if validateMessage != "" {
		rules := &validate.MessageRules{}
		if err := x.be.unmarshalFromText(rules, validateMessage); err != nil {
			return err
		}
		x.addMessageExtensionImports(rules.ProtoReflect())
		x.p.P("  option (buf.validate.message) = {", x.be.marshalToText(rules), "};")
	}
	x.p.P("")

	md := x.findMDFromGeneratedProtos(x.ws.Name)
	reserved := x.assignFieldNumbers(x.ws.Fields, md)
	x.printReserved(1, reserved)
	// generate the fields
	depth := 1
	for _, field := range x.ws.Fields {
		var fd protoreflect.FieldDescriptor
		if md != nil {
			fd = md.Fields().ByNumber(protoreflect.FieldNumber(field.GetNumber()))
		}
		if err := x.exportField(depth, field, x.ws.Name, fd); err != nil {
			return err
		}
	}
	x.p.P("}")
	if !x.isLastSheet {
		x.p.P("")
	}
	return nil
}

func (x *sheetExporter) exportField(depth int, field *internalpb.Field, prefix string, oldFD protoreflect.FieldDescriptor) error {
	label := ""
	if x.ws.GetOptions().GetFieldPresence() &&
		types.IsScalarType(field.FullType) &&
		!types.IsWellKnownMessage(field.FullType) {
		label = "optional "
	}
	note := ""
	if field.Note != "" {
		note = " // " + field.Note
	}
	// Parse field-level validate into FieldRules.
	var fieldRules *validate.FieldRules
	validateField := field.Options.GetProp().GetValidate()
	if field.ListEntry != nil || field.MapEntry != nil {
		// use complex validate for list/map fields.
		validateField = field.Options.GetProp().GetValidateComplex()
	}
	if validateField != "" {
		fieldRules = &validate.FieldRules{}
		if err := x.be.unmarshalFromText(fieldRules, validateField); err != nil {
			return err
		}
		x.addMessageExtensionImports(fieldRules.ProtoReflect())
	}
	// Parse message-level validate into MessageRules.
	var msgRules *validate.MessageRules
	validateMessage := field.Options.GetProp().GetValidateMessage()
	if validateMessage != "" {
		msgRules = &validate.MessageRules{}
		if err := x.be.unmarshalFromText(msgRules, validateMessage); err != nil {
			return err
		}
		x.addMessageExtensionImports(msgRules.ProtoReflect())
	}
	// Clear Validate, ValidateComplex, and ValidateMessage after parsing into
	// field or message rules, so they are not exported as raw strings into the
	// generated proto file.
	if field.Options.GetProp() != nil {
		field.Options.Prop.Validate = ""
		field.Options.Prop.ValidateComplex = ""
		field.Options.Prop.ValidateMessage = ""
	}

	x.p.P(printer.Indent(depth), label, field.FullType, " ", field.Name, " = ", field.Number, " ", x.be.genFieldOptionsString(field.Options, fieldRules), ";", note)

	var oldMD protoreflect.MessageDescriptor
	typeName := field.Type
	fullTypeName := field.FullType
	if field.ListEntry != nil {
		typeName = field.ListEntry.ElemType
		fullTypeName = field.ListEntry.ElemFullType
		if oldFD != nil {
			oldMD = oldFD.Message()
		}
	} else if field.MapEntry != nil {
		typeName = field.MapEntry.ValueType
		fullTypeName = field.MapEntry.ValueFullType
		if oldFD != nil {
			if v := oldFD.MapValue(); v != nil {
				oldMD = v.Message()
			}
		}
	} else {
		if oldFD != nil {
			oldMD = oldFD.Message()
		}
	}

	if types.IsWellKnownMessage(fullTypeName) {
		importPath := types.GetWellKnownMessageImport(fullTypeName)
		x.Imports[importPath] = true
	}

	if field.Predefined {
		// import the predefined type's parent filename.
		// NOTE: excludes self.
		if typeInfo := x.typeInfos.GetByFullName(protoreflect.FullName(fullTypeName)); typeInfo != nil &&
			typeInfo.ParentFilename != x.be.GetProtoFilePath() {
			x.Imports[typeInfo.ParentFilename] = true
		}
	} else {
		nestedMsgName := prefix + "." + typeName
		switch {
		case field.Fields != nil:
			// iff field is a map or list and message type is not imported.
			if isSameFieldMessageType(field, x.nestedMessages[nestedMsgName]) {
				// if the nested message is the same as the previous one,
				// just use the previous one, and don't generate a new one.
				return nil
			}
		case !types.IsScalarType(typeName):
			if _, ok := x.nestedMessages[nestedMsgName]; ok {
				// if the nested message has the same name with the previous one,
				// just use the previous one, and don't generate a new one.
				return nil
			}
		default:
			return nil
		}
		// bookkeeping this nested message, so we can check if we can reuse it later.
		x.nestedMessages[nestedMsgName] = field

		// x.g.P("")
		x.p.P(printer.Indent(depth), "message ", typeName, " {")

		// Handle validate_message for nested message
		if msgRules != nil {
			x.p.P(printer.Indent(depth+1), "option (buf.validate.message) = {", x.be.marshalToText(msgRules), "};")
		}

		reserved := x.assignFieldNumbers(field.Fields, oldMD)
		x.printReserved(depth+1, reserved)
		for _, subField := range field.Fields {
			var nestedOldFD protoreflect.FieldDescriptor
			if oldMD != nil {
				nestedOldFD = oldMD.Fields().ByNumber(protoreflect.FieldNumber(subField.GetNumber()))
			}
			if err := x.exportField(depth+1, subField, nestedMsgName, nestedOldFD); err != nil {
				return err
			}
		}
		x.p.P(printer.Indent(depth), "}")
	}
	return nil
}

func (x *bookExporter) genFieldOptionsString(opts *tableaupb.FieldOptions, fieldRules *validate.FieldRules) string {
	jsonName := ""
	deprecated := false
	// remember and then clear protobuf built-in options
	if opts.Prop != nil {
		jsonName = opts.Prop.JsonName
		deprecated = opts.Prop.Deprecated
		opts.Prop.JsonName = ""
		opts.Prop.Deprecated = false

		// set nil if field prop is empty
		if IsEmptyFieldProp(opts.Prop) {
			opts.Prop = nil
		}
	}

	// compose this field options
	fieldOpts := "[(tableau.field) = {" + x.marshalToText(opts) + "}"
	if jsonName != "" {
		fieldOpts += `, json_name="` + jsonName + `"`
	}
	if deprecated {
		fieldOpts += ", deprecated = true"
	}
	if fieldRules != nil {
		fieldOpts += `, (buf.validate.field) = {` + x.marshalToText(fieldRules) + `}`
	}
	fieldOpts += "]"
	return fieldOpts
}

func (x *bookExporter) marshalToText(m proto.Message) string {
	// text := proto.CompactTextString(field.Options)
	bin, err := prototext.MarshalOptions{Resolver: x.gen.ProtoRegistryTypes}.Marshal(m)
	if err != nil {
		panic(err)
	}
	// NOTE: remove redundant spaces/whitespace from a string
	// refer: https://stackoverflow.com/questions/37290693/how-to-remove-redundant-spaces-whitespace-from-a-string-in-golang
	text := strings.Join(strings.Fields(string(bin)), " ")
	return text
}

func (x *bookExporter) unmarshalFromText(m proto.Message, s string) error {
	err := prototext.UnmarshalOptions{Resolver: x.gen.ProtoRegistryTypes}.Unmarshal([]byte(s), m)
	return xerrors.Wrap(err)
}

func isSameFieldMessageType(left, right *internalpb.Field) bool {
	if left.GetType() == right.GetType() &&
		left.GetFullType() == right.GetFullType() &&
		len(left.GetFields()) == len(right.GetFields()) {
		for i, l := range left.GetFields() {
			r := right.GetFields()[i]
			if !isSameFieldMessageType(l, r) {
				return false
			}
		}
		return true
	}
	return false
}

// addMessageExtensionImports recursively walks the given proto message to find
// all set fields (including extensions), and adds the corresponding proto file imports.
func (x *sheetExporter) addMessageExtensionImports(m protoreflect.Message) {
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		// Import the proto file that defines this field (including extensions).
		importPath := string(fd.ParentFile().Path())
		if importPath != x.be.GetProtoFilePath() {
			x.Imports[importPath] = true
		}
		// Recurse into sub-messages to find nested fields/extensions.
		if fd.Kind() == protoreflect.MessageKind {
			switch {
			case fd.IsList():
				list := v.List()
				for i := 0; i < list.Len(); i++ {
					x.addMessageExtensionImports(list.Get(i).Message())
				}
			case fd.IsMap() && fd.MapValue().Kind() == protoreflect.MessageKind:
				v.Map().Range(func(_ protoreflect.MapKey, val protoreflect.Value) bool {
					x.addMessageExtensionImports(val.Message())
					return true
				})
			default:
				x.addMessageExtensionImports(v.Message())
			}
		}
		return true
	})
}
