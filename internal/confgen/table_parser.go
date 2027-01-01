package confgen

import (
	"fmt"
	"strconv"

	"github.com/tableauio/tableau/internal/confgen/fieldprop"
	"github.com/tableauio/tableau/internal/importer/book"
	"github.com/tableauio/tableau/internal/importer/book/tableparser"
	"github.com/tableauio/tableau/internal/strcase"
	"github.com/tableauio/tableau/internal/types"
	"github.com/tableauio/tableau/internal/x/xerrors"
	"github.com/tableauio/tableau/internal/x/xproto"
	"github.com/tableauio/tableau/proto/tableaupb"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type tableParser struct {
	*sheetParser
}

func joinColumnName(prefix, name string) string {
	if prefix == "" {
		return name
	}
	return prefix + name
}

func (p *tableParser) Parse(protomsg proto.Message, sheet *book.Sheet) error {
	var table book.Tabler
	if p.sheetOpts.Transpose {
		// NOTE: we cannot use sheet.Tabler(), because the sheet meta is
		// [internalpb.Metasheet] from metasheet in Excel/CSV, not
		// [tableaupb.WorksheetOptions] from protobuf message options in proto file.
		table = sheet.Table.Transpose()
	} else {
		table = sheet.Table
	}
	return p.parse(protomsg, table)
}

func (p *tableParser) parse(protomsg proto.Message, table book.Tabler) error {
	msg := protomsg.ProtoReflect()
	// NOTE: the global options has been merged into book options on protogen,
	// so there is no need to set it here.
	header := tableparser.NewHeader(p.sheetOpts, p.bookOpts, nil)
	err := tableparser.RangeDataRows(table, header, func(r *book.Row) error {
		if p.sheetCollector.IsFull() {
			return p.sheetCollector.Join()
		}
		_, rowErr := p.parseMessage(nil, msg, r, "", "")
		if rowErr != nil {
			if err := p.sheetCollector.Collect(rowErr); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if p.sheetCollector.HasErrors() {
		return p.sheetCollector.Join()
	}
	return nil
}

// parseMessage parses all fields of a protobuf message.
func (p *tableParser) parseMessage(parentField *Field, msg protoreflect.Message, r *book.Row, prefix, cardPrefix string) (present bool, err error) {
	md := msg.Descriptor()
	if xproto.IsUnion(md) {
		return p.parseUnionMessage(msg, parentField, r, prefix, cardPrefix)
	}
	for i := 0; i < md.Fields().Len(); i++ {
		fd := md.Fields().Get(i)
		field := p.parseFieldDescriptor(fd).inheritParentFieldProp(parentField)
		newCardPrefix := cardPrefix
		if fd.IsMap() || fd.IsList() || fd.Kind() == protoreflect.MessageKind {
			newCardPrefix = cardPrefix + "." + string(fd.Name())
		}
		fieldPresent, fieldErr := p.parseField(field, msg, r, prefix, newCardPrefix)
		if fieldErr != nil {
			fieldErr = xerrors.WrapKV(fieldErr,
				xerrors.KeyPBFieldType, xproto.GetFieldTypeName(fd),
				xerrors.KeyPBFieldName, fd.FullName(),
				xerrors.KeyPBFieldOpts, field.opts)
			if err := p.sheetCollector.Collect(fieldErr); err != nil {
				return false, err
			}
			continue
		}
		if fieldPresent {
			// The message is treated as present if at least one field is present.
			present = true
		}
	}
	return present, nil
}

func (p *tableParser) parseField(field *Field, msg protoreflect.Message, r *book.Row, prefix, cardPrefix string) (present bool, err error) {
	// log.Debug(field.fd.ContainingMessage().FullName())
	if field.fd.IsMap() {
		return p.parseMapField(field, msg, r, prefix, cardPrefix)
	} else if field.fd.IsList() {
		return p.parseListField(field, msg, r, prefix, cardPrefix)
	} else if field.fd.Kind() == protoreflect.MessageKind {
		if xproto.IsUnionField(field.fd) {
			return p.parseUnionField(field, msg, r, prefix, cardPrefix)
		}
		return p.parseStructField(field, msg, r, prefix, cardPrefix)
	} else {
		return p.parseScalarField(field, msg, r, prefix)
	}
}

func (p *tableParser) parseMapField(field *Field, msg protoreflect.Message, r *book.Row, prefix, cardPrefix string) (present bool, err error) {
	layout := parseTableMapLayout(field.opts.GetLayout())
	switch layout {
	case tableaupb.Layout_LAYOUT_VERTICAL:
		// map default layout treated as virtical
		return p.parseVerticalMapField(field, msg, r, prefix, cardPrefix)
	case tableaupb.Layout_LAYOUT_HORIZONTAL:
		return p.parseHorizontalMapField(field, msg, r, prefix, cardPrefix)
	case tableaupb.Layout_LAYOUT_INCELL:
		// NOTE(Wenchy): Even though named as incell, it still can merge
		// multiple vertical/horizontal cells if provided, as map is a
		// composite type with cardinality. In practice, it is a very useful.
		return p.parseIncellMapField(field, msg, r, prefix)
	default:
		return false, xerrors.Newf("unknown layout: %v", layout)
	}
}

func (p *tableParser) parseVerticalMapField(field *Field, msg protoreflect.Message, r *book.Row, prefix, cardPrefix string) (present bool, err error) {
	if field.fd.MapValue().Kind() != protoreflect.MessageKind {
		return false, xerrors.Newf("vertical map value as scalar type is not supported")
	}
	newPrefix := joinColumnName(prefix, field.opts.Name)
	keyColName := newPrefix + field.opts.Key
	cell, err := r.Cell(keyColName, p.IsFieldOptional(field))
	if err != nil {
		return false, err
	}
	reflectMap := msg.Mutable(field.fd).Map()
	newMapKey, keyPresent, err := p.parseMapKey(field, cell.Data)
	if err != nil {
		return false, xerrors.WrapKV(err, r.CellDebugKV(keyColName)...)
	}
	newCardPrefix := cardPrefix + "." + escapeMapKey(newMapKey.Value())
	// value must be empty if key not present
	if !keyPresent && reflectMap.Has(newMapKey) {
		tempCheckMapValue := reflectMap.NewValue()
		valuePresent, err := p.parseMessage(field, tempCheckMapValue.Message(), r, newPrefix, newCardPrefix)
		if err != nil {
			return false, xerrors.WrapKV(err, r.CellDebugKV(keyColName)...)
		}
		if valuePresent {
			return false, xerrors.WrapKV(xerrors.E2017(xproto.GetFieldTypeName(field.fd)), r.CellDebugKV(keyColName)...)
		}
		return false, nil
	}
	var newMapValue protoreflect.Value
	newMapKeyExisted := reflectMap.Has(newMapKey)
	if newMapKeyExisted {
		// check map key unique
		if err := p.checkMapKeyUnique(field, cell.Data); err != nil {
			return false, xerrors.WrapKV(err, r.CellDebugKV(keyColName)...)
		}
		// check map key sequence
		if err := p.checkMapKeySequence(field, reflectMap, cell.Data, true); err != nil {
			return false, xerrors.WrapKV(err, r.CellDebugKV(keyColName)...)
		}
		if err := p.checkMapKeyOrder(field, cardPrefix, newMapKey); err != nil {
			return false, xerrors.WrapKV(err, r.CellDebugKV(keyColName)...)
		}
		newMapValue = reflectMap.Mutable(newMapKey)
	} else {
		// check map key sequence
		if err := p.checkMapKeySequence(field, reflectMap, cell.Data, false); err != nil {
			return false, xerrors.WrapKV(err, r.CellDebugKV(keyColName)...)
		}
		newMapValue = reflectMap.NewValue()
	}
	valuePresent, err := p.parseMessage(field, newMapValue.Message(), r, newPrefix, newCardPrefix)
	if err != nil {
		return false, err
	}
	if !keyPresent && !valuePresent {
		// key and value are both not present.
		return false, nil
	}
	if !newMapKeyExisted {
		if err := p.checkMapKeyOrder(field, cardPrefix, newMapKey); err != nil {
			return false, xerrors.WrapKV(err, r.CellDebugKV(keyColName)...)
		}
		// check map value's sub-field prop
		dupName, err := p.checkSubFieldProp(field, cardPrefix, newMapValue)
		if err != nil {
			return false, xerrors.WrapKV(err, r.CellDebugKV(newPrefix+dupName)...)
		}
	}
	reflectMap.Set(newMapKey, newMapValue)
	return true, nil
}

func (p *tableParser) parseHorizontalMapField(field *Field, msg protoreflect.Message, r *book.Row, prefix, cardPrefix string) (present bool, err error) {
	if field.fd.MapValue().Kind() != protoreflect.MessageKind {
		return false, xerrors.Newf("horizontal map value as scalar type is not supported")
	}
	newPrefix := joinColumnName(prefix, field.opts.Name)
	detectedSize := r.GetCellCountWithPrefix(newPrefix)
	if detectedSize <= 0 {
		if p.IsFieldOptional(field) {
			// map field not found and is optional, just return false, nil.
			return false, nil
		}
		return false, xerrors.WrapKV(xerrors.E2029(field.opts.Name, "map"), r.CellDebugKV(newPrefix)...)
	}
	fixedSize := fieldprop.GetSize(field.opts.Prop, detectedSize)
	size := detectedSize
	if fixedSize > 0 && fixedSize < detectedSize {
		// squeeze to specified fixed size
		size = fixedSize
	}
	checkRemainFlag := false
	// log.Debug("prefix size: ", size)
	mapValue := msg.NewField(field.fd)
	reflectMap := mapValue.Map()
	// Without aggregation each row repeats the same map, so key order starts over.
	if !field.opts.GetProp().GetAggregate() {
		delete(p.keyOrders, cardPrefix)
	}
	for i := 1; i <= size; i++ {
		elemPrefix := newPrefix + strconv.Itoa(i)
		keyColName := elemPrefix + field.opts.Key
		cell, err := r.Cell(keyColName, p.IsFieldOptional(field))
		if err != nil {
			return false, err
		}
		newMapKey, keyPresent, err := p.parseMapKey(field, cell.Data)
		if err != nil {
			return false, xerrors.WrapKV(err, r.CellDebugKV(keyColName)...)
		}
		newCardPrefix := cardPrefix + "." + escapeMapKey(newMapKey.Value())
		// value must be empty if key not present
		if !keyPresent && reflectMap.Has(newMapKey) {
			tempCheckMapValue := reflectMap.NewValue()
			valuePresent, err := p.parseMessage(field, tempCheckMapValue.Message(), r, elemPrefix, newCardPrefix)
			if err != nil {
				return false, err
			}
			if valuePresent {
				return false, xerrors.WrapKV(xerrors.E2017(xproto.GetFieldTypeName(field.fd)), r.CellDebugKV(keyColName)...)
			}
			break
		}
		var newMapValue protoreflect.Value
		newMapKeyExisted := reflectMap.Has(newMapKey)
		if newMapKeyExisted {
			// check map key unique
			if err := p.checkMapKeyUnique(field, cell.Data); err != nil {
				return false, xerrors.WrapKV(err, r.CellDebugKV(keyColName)...)
			}
			// check map key sequence
			if err := p.checkMapKeySequence(field, reflectMap, cell.Data, true); err != nil {
				return false, xerrors.WrapKV(err, r.CellDebugKV(keyColName)...)
			}
			if err := p.checkMapKeyOrder(field, cardPrefix, newMapKey); err != nil {
				return false, xerrors.WrapKV(err, r.CellDebugKV(keyColName)...)
			}
			newMapValue = reflectMap.Mutable(newMapKey)
		} else {
			// check map key sequence
			if err := p.checkMapKeySequence(field, reflectMap, cell.Data, false); err != nil {
				return false, xerrors.WrapKV(err, r.CellDebugKV(keyColName)...)
			}
			newMapValue = reflectMap.NewValue()
		}
		valuePresent, err := p.parseMessage(field, newMapValue.Message(), r, elemPrefix, newCardPrefix)
		if err != nil {
			return false, xerrors.WrapKV(err, r.CellDebugKV(keyColName)...)
		}
		if checkRemainFlag {
			// Both key and value are not present.
			// Check that no empty item is existed in between, so we should guarantee
			// that all the remaining items are not present, otherwise report error!
			if keyPresent || valuePresent {
				return false, xerrors.NewKV("map items are not present continuously", r.CellDebugKV(keyColName)...)
			}
			continue
		}
		if !keyPresent && !valuePresent && !fieldprop.IsFixed(field.opts.Prop) {
			checkRemainFlag = true
			continue
		}
		if !newMapKeyExisted {
			if err := p.checkMapKeyOrder(field, cardPrefix, newMapKey); err != nil {
				return false, xerrors.WrapKV(err, r.CellDebugKV(keyColName)...)
			}
			// check map value's sub-field prop
			dupName, err := p.checkSubFieldProp(field, cardPrefix, newMapValue)
			if err != nil {
				return false, xerrors.WrapKV(err, r.CellDebugKV(elemPrefix+dupName)...)
			}
		}
		reflectMap.Set(newMapKey, newMapValue)
	}
	present = mapValue.Map().Len() != 0
	if present {
		// Cross-row handling for horizontal map:
		//   - Aggregate mode: merge per-row maps by key; duplicate keys => E2005.
		//   - Default mode: each row must produce the same map, otherwise E2023.
		if msg.Has(field.fd) {
			if field.opts.GetProp().GetAggregate() {
				existingMap := msg.Mutable(field.fd).Map()
				var err error
				mapValue.Map().Range(func(key protoreflect.MapKey, value protoreflect.Value) bool {
					if existingMap.Has(key) {
						err = xerrors.E2005(key)
						return false
					}
					existingMap.Set(key, value)
					return true
				})
				if err != nil {
					return false, xerrors.WrapKV(err, r.CellDebugKV(newPrefix)...)
				}
			} else {
				existingValue := msg.Get(field.fd)
				if !existingValue.Equal(mapValue) {
					return false, xerrors.WrapKV(xerrors.E2023(mapValues(mapValue.Map()), mapValues(existingValue.Map())), r.CellDebugKV(newPrefix)...)
				}
			}
		} else {
			msg.Set(field.fd, mapValue)
		}
	}
	return true, nil
}

func (p *tableParser) parseIncellMapField(field *Field, msg protoreflect.Message, r *book.Row, prefix string) (present bool, err error) {
	var cell *book.Cell
	colName := joinColumnName(prefix, field.opts.Name)
	if cell, err = r.Cell(colName, p.IsFieldOptional(field)); err != nil {
		return false, err
	}
	mapValue := msg.NewField(field.fd)
	valueFd := field.fd.MapValue()
	if valueFd.Kind() != protoreflect.MessageKind {
		err = p.parseIncellMapWithSimpleKV(field, mapValue.Map(), cell.Data)
	} else if !types.CheckMessageWithOnlyKVFields(valueFd.Message()) {
		err = xerrors.Newf("map value type is not KV struct, and is not supported")
	} else {
		err = p.parseIncellMapWithValueAsSimpleKVMessage(field, mapValue.Map(), cell.Data)
	}
	if err != nil {
		return false, xerrors.WrapKV(err, r.CellDebugKV(colName)...)
	}
	present = mapValue.Map().Len() != 0
	if present {
		// Cross-row handling for incell map:
		//   - Aggregate mode: collect per-row maps by key; duplicate keys => E2005.
		//   - Default mode: each row must produce the same map, otherwise E2023.
		if msg.Has(field.fd) {
			if field.opts.GetProp().GetAggregate() {
				existingMap := msg.Mutable(field.fd).Map()
				var err error
				mapValue.Map().Range(func(key protoreflect.MapKey, value protoreflect.Value) bool {
					if existingMap.Has(key) {
						// incell map key must be unique
						err = xerrors.E2005(key)
						return false
					}
					existingMap.Set(key, value)
					return true
				})
				if err != nil {
					return false, xerrors.WrapKV(err, r.CellDebugKV(colName)...)
				}
			} else {
				existingValue := msg.Get(field.fd)
				if !existingValue.Equal(mapValue) {
					return false, xerrors.WrapKV(xerrors.E2023(mapValue, existingValue), r.CellDebugKV(colName)...)
				}
			}
		} else {
			msg.Set(field.fd, mapValue)
		}
	}
	return msg.Has(field.fd), nil
}

func (p *tableParser) parseListField(field *Field, msg protoreflect.Message, r *book.Row, prefix, cardPrefix string) (present bool, err error) {
	layout := parseTableListLayout(field.opts.GetLayout())
	switch layout {
	case tableaupb.Layout_LAYOUT_VERTICAL:
		return p.parseVerticalListField(field, msg, r, prefix, cardPrefix)
	case tableaupb.Layout_LAYOUT_HORIZONTAL, tableaupb.Layout_LAYOUT_DEFAULT:
		// list default layout treated as horizontal
		return p.parseHorizontalListField(field, msg, r, prefix, cardPrefix)
	case tableaupb.Layout_LAYOUT_INCELL:
		// NOTE(Wenchy): Even though named as incell, it still can merge
		// multiple vertical/horizontal cells if provided, as list is a
		// composite type with cardinality. In practice, it is a very useful.
		return p.parseIncellListField(field, msg, r, prefix, cardPrefix)
	default:
		return false, xerrors.Newf("unknown layout: %v", layout)
	}
}

func (p *tableParser) parseVerticalListField(field *Field, msg protoreflect.Message, r *book.Row, prefix, cardPrefix string) (present bool, err error) {
	if field.fd.Kind() != protoreflect.MessageKind {
		return false, xerrors.Newf("vertical list element as scalar type is not supported")
	}
	// Read the existing list without materializing an empty mutable list. This
	// keeps rows that do not contribute an element allocation-free.
	existingList := msg.Get(field.fd).List()
	elemPresent := false
	var elemValue protoreflect.Value
	newPrefix := joinColumnName(prefix, field.opts.Name)
	newCardPrefix := cardPrefix + "." + strconv.Itoa(existingList.Len())
	// struct list
	if field.opts.Key != "" {
		// KeyedList means the list is keyed by the specified Key option.
		keyColName := newPrefix + field.opts.Key
		md := field.fd.Message()
		fd := p.findFieldByName(md, field.opts.Key)
		if fd == nil {
			return false, xerrors.NewKV(fmt.Sprintf("key field not found in proto definition: %s", field.opts.Key), r.CellDebugKV(keyColName)...)
		}
		cell, err := r.Cell(keyColName, p.IsFieldOptional(field))
		if err != nil {
			return false, err
		}
		key, keyPresent, err := p.parseFieldValue(fd, cell.Data, field.opts.Prop)
		if err != nil {
			return false, xerrors.WrapKV(err, r.CellDebugKV(keyColName)...)
		}
		keyedListElemExisted := false
		for i := 0; i < existingList.Len(); i++ {
			elemVal := existingList.Get(i)
			if elemVal.Message().Get(fd).Equal(key) {
				elemValue = elemVal
				keyedListElemExisted = true
				break
			}
		}
		if keyedListElemExisted {
			if err := p.checkListKeyUnique(field, cell.Data); err != nil {
				return false, xerrors.WrapKV(err, r.CellDebugKV(keyColName)...)
			}
			if err := p.checkListKeySequence(field, existingList, cell.Data, true); err != nil {
				return false, xerrors.WrapKV(err, r.CellDebugKV(keyColName)...)
			}
			if err := p.checkKeyOrder(fd, cardPrefix, key); err != nil {
				return false, xerrors.WrapKV(err, r.CellDebugKV(keyColName)...)
			}
		} else {
			if err := p.checkListKeySequence(field, existingList, cell.Data, false); err != nil {
				return false, xerrors.WrapKV(err, r.CellDebugKV(keyColName)...)
			}
			// set as present only if key is not existed
			elemPresent = !keyedListElemExisted
		}
		if !keyedListElemExisted {
			elemValue = existingList.NewElement()
		}
		// For KeyedList, use key but not len(list) as cardinality
		newCardPrefix := cardPrefix + "." + escapeMapKey(key)
		present, err := p.parseMessage(field, elemValue.Message(), r, newPrefix, newCardPrefix)
		if err != nil {
			return false, err
		}
		if !keyPresent && !present {
			return false, nil
		}
	} else if xproto.IsUnionField(field.fd) {
		// cross-cell union list
		elemValue = existingList.NewElement()
		elemPresent, err = p.parseUnionMessage(elemValue.Message(), field, r, newPrefix, newCardPrefix)
		if err != nil {
			return false, xerrors.Wrapf(err, "failed to parse cross-cell union list")
		}
	} else {
		// cross-cell struct list
		elemValue = existingList.NewElement()
		elemPresent, err = p.parseMessage(field, elemValue.Message(), r, newPrefix, newCardPrefix)
		if err != nil {
			return false, xerrors.Wrapf(err, "failed to parse cross-cell struct list")
		}
	}
	if elemPresent {
		// check list elem's sub-field prop
		subFieldOptName, err := p.checkListElement(field, cardPrefix, elemValue)
		if err != nil {
			return false, xerrors.WrapKV(err, r.CellDebugKV(newPrefix+subFieldOptName)...)
		}
		msg.Mutable(field.fd).List().Append(elemValue)
		present = true
	}
	return
}

func (p *tableParser) parseHorizontalListField(field *Field, msg protoreflect.Message, r *book.Row, prefix, cardPrefix string) (present bool, err error) {
	listValue := msg.NewField(field.fd)
	list := listValue.List()
	newPrefix := joinColumnName(prefix, field.opts.Name)
	detectedSize := r.GetCellCountWithPrefix(newPrefix)
	if detectedSize <= 0 {
		if p.IsFieldOptional(field) {
			// list field not found and is optional, just return false, nil.
			return false, nil
		}
		return false, xerrors.WrapKV(xerrors.E2029(field.opts.Name, "list"), r.CellDebugKV(newPrefix)...)
	}
	fixedSize := fieldprop.GetSize(field.opts.Prop, detectedSize)
	size := detectedSize
	if fixedSize > 0 && fixedSize < detectedSize {
		// squeeze to specified fixed size
		size = fixedSize
	}
	var firstNonePresentIndex int
	for i := 1; i <= size; i++ {
		elemPresent := false
		var elemValue protoreflect.Value
		elemPrefix := newPrefix + strconv.Itoa(i)
		newCardPrefix := cardPrefix + "." + strconv.Itoa(list.Len())
		var cell *book.Cell
		if field.fd.Kind() == protoreflect.MessageKind {
			if types.IsWellKnownMessage(field.fd.Message().FullName()) {
				// horizontal well-known list
				if cell, err = r.Cell(elemPrefix, p.IsFieldOptional(field)); err != nil {
					return false, err
				}
				elemValue, elemPresent, err = p.parseFieldValue(field.fd, cell.Data, field.opts.Prop)
			} else if xproto.IsUnionField(field.fd) {
				// horizontal union list
				elemValue = list.NewElement()
				elemPresent, err = p.parseUnionMessage(elemValue.Message(), field, r, elemPrefix, newCardPrefix)
			} else if field.opts.Span == tableaupb.Span_SPAN_INNER_CELL {
				// horizontal incell-struct list
				elemValue = list.NewElement()
				if cell, err = r.Cell(elemPrefix, p.IsFieldOptional(field)); err != nil {
					return false, err
				}
				elemPresent, err = p.parseIncellStruct(field, elemValue, cell.Data, field.sep)
			} else {
				// horizontal struct list
				elemValue = list.NewElement()
				elemPresent, err = p.parseMessage(field, elemValue.Message(), r, elemPrefix, newCardPrefix)
			}
			// TODO: support horizontal KeyedList
		} else {
			// scalar list
			if cell, err = r.Cell(elemPrefix, p.IsFieldOptional(field)); err != nil {
				return false, err
			}
			elemValue, elemPresent, err = p.parseFieldValue(field.fd, cell.Data, field.opts.Prop)
		}
		if err != nil {
			return false, xerrors.WrapKV(err, r.CellDebugKV(elemPrefix)...)
		}
		if firstNonePresentIndex != 0 {
			// Check that no empty elements are existed in begin or middle.
			// Guarantee all the remaining elements are not present,
			// otherwise report error!
			if elemPresent {
				return false, xerrors.WrapKV(xerrors.E2016(firstNonePresentIndex, i), r.CellDebugKV(elemPrefix)...)
			}
			continue
		}
		if !elemPresent && !fieldprop.IsFixed(field.opts.Prop) {
			firstNonePresentIndex = i
			continue
		}
		// check list elem's sub-field prop
		subFieldOptName, err := p.checkListElement(field, cardPrefix, elemValue)
		if err != nil {
			return false, xerrors.WrapKV(err, r.CellDebugKV(elemPrefix+subFieldOptName)...)
		}
		list.Append(elemValue)
	}
	if fieldprop.IsFixed(field.opts.Prop) {
		for list.Len() < fixedSize {
			// append empty elements to the specified length.
			list.Append(list.NewElement())
		}
	}
	present = listValue.List().Len() != 0
	if present {
		// Cross-row handling for horizontal list:
		//   - Aggregate mode: append elements from each row; keyed-list checks E2028.
		//   - Default mode: each row must produce the same list, otherwise E2023.
		if msg.Has(field.fd) {
			if field.opts.GetProp().GetAggregate() {
				existingList := msg.Mutable(field.fd).List()
				// Resolve the key sub-field descriptor once for message keyed-list.
				keyFd := findKeyFieldDescriptor(p.ctx, field.fd, field.opts.GetKey())
				for i := range listValue.List().Len() {
					newValue := listValue.List().Get(i)
					if field.opts.GetKey() != "" {
						// check duplicate elems for keyed-list:
						//   - scalar/enum keyed-list: element itself is the key.
						//   - message keyed-list: compare only the key sub-field.
						for j := range existingList.Len() {
							elemVal := existingList.Get(j)
							var dup bool
							if keyFd != nil {
								dup = elemVal.Message().Get(keyFd).Equal(newValue.Message().Get(keyFd))
							} else {
								dup = elemVal.Equal(newValue)
							}
							if dup {
								return false, xerrors.WrapKV(xerrors.E2028(newValue), r.CellDebugKV(newPrefix)...)
							}
						}
					}
					existingList.Append(newValue)
				}
			} else {
				existingValue := msg.Get(field.fd)
				if !existingValue.Equal(listValue) {
					return false, xerrors.WrapKV(xerrors.E2023(listValues(listValue.List()), listValues(existingValue.List())), r.CellDebugKV(newPrefix)...)
				}
			}
		} else {
			msg.Set(field.fd, listValue)
		}
	}
	return msg.Has(field.fd), nil
}

func (p *tableParser) parseIncellListField(field *Field, msg protoreflect.Message, r *book.Row, prefix, cardPrefix string) (present bool, err error) {
	var cell *book.Cell
	colName := joinColumnName(prefix, field.opts.Name)
	if cell, err = r.Cell(colName, p.IsFieldOptional(field)); err != nil {
		return false, err
	}
	listValue := msg.NewField(field.fd)
	err = p.parseIncellList(field, listValue.List(), cardPrefix, cell.Data)
	if err != nil {
		return false, xerrors.WrapKV(err, r.CellDebugKV(colName)...)
	}
	present = listValue.List().Len() != 0
	if present {
		if msg.Has(field.fd) {
			if field.opts.GetProp().GetAggregate() {
				existingList := msg.Mutable(field.fd).List()
				// Resolve the key sub-field descriptor once for message keyed-list.
				keyFd := findKeyFieldDescriptor(p.ctx, field.fd, field.opts.GetKey())
				for i := range listValue.List().Len() {
					newValue := listValue.List().Get(i)
					if field.opts.GetKey() != "" {
						// check duplicate elems for keyed-list:
						//   - scalar/enum keyed-list: element itself is the key.
						//   - message keyed-list: compare only the key sub-field.
						for j := range existingList.Len() {
							elemVal := existingList.Get(j)
							var dup bool
							if keyFd != nil {
								dup = elemVal.Message().Get(keyFd).Equal(newValue.Message().Get(keyFd))
							} else {
								dup = elemVal.Equal(newValue)
							}
							if dup {
								return false, xerrors.WrapKV(xerrors.E2028(newValue), r.CellDebugKV(colName)...)
							}
						}
					}
					existingList.Append(newValue)
				}
			} else {
				// Default mode: each row must produce the same incell list (E2023).
				existingValue := msg.Get(field.fd)
				if !existingValue.Equal(listValue) {
					return false, xerrors.WrapKV(xerrors.E2023(listValues(listValue.List()), listValues(existingValue.List())), r.CellDebugKV(colName)...)
				}
			}
		} else {
			msg.Set(field.fd, listValue)
		}
	}
	return msg.Has(field.fd), nil
}

func (p *tableParser) parseStructField(field *Field, msg protoreflect.Message, r *book.Row, prefix, cardPrefix string) (present bool, err error) {
	// NOTE(wenchy): [proto.Equal] treats a nil message as not equal to an empty one.
	// doc: [Equal](https://pkg.go.dev/google.golang.org/protobuf/proto?tab=doc#Equal)
	// issue: [APIv2: protoreflect: consider Message nilness test](https://github.com/golang/protobuf/issues/966)
	//
	//   nilMessage = (*MyMessage)(nil)
	//   emptyMessage = new(MyMessage)
	//
	//   Equal(nil, nil)                   // true
	//   Equal(nil, nilMessage)            // false
	//   Equal(nil, emptyMessage)          // false
	//   Equal(nilMessage, nilMessage)     // true
	//   Equal(nilMessage, emptyMessage)   // ??? false
	//   Equal(emptyMessage, emptyMessage) // true
	//
	// Case: `subMsg := msg.Mutable(fd).Message()`
	// `Message.Mutable` will allocate new "empty message", and is not equal to "nil"
	//
	// Solution:
	//  1. spawn two values: `emptyValue` and `structValue`
	//  2. set `structValue` back to field if `structValue` is not equal to `emptyValue`
	var structValue protoreflect.Value

	var cell *book.Cell
	newPrefix := joinColumnName(prefix, field.opts.Name)
	if types.IsWellKnownMessage(field.fd.Message().FullName()) {
		// well-known struct
		if cell, err = r.Cell(newPrefix, p.IsFieldOptional(field)); err != nil {
			return false, err
		}
		structValue, present, err = p.parseFieldValue(field.fd, cell.Data, field.opts.Prop)
	} else if field.opts.Span == tableaupb.Span_SPAN_INNER_CELL {
		// incell struct
		structValue = msg.NewField(field.fd)
		if cell, err = r.Cell(newPrefix, p.IsFieldOptional(field)); err != nil {
			return false, err
		}
		present, err = p.parseIncellStruct(field, structValue, cell.Data, field.sep)
	} else {
		// cross-cell struct
		structValue = msg.NewField(field.fd)
		present, err = p.parseMessage(field, structValue.Message(), r, newPrefix, cardPrefix)
	}

	if err != nil {
		return false, xerrors.WrapKV(err, r.CellDebugKV(newPrefix)...)
	}
	if present {
		// Cross-row consistency: each row must produce the same struct value.
		if msg.Has(field.fd) {
			existingValue := msg.Get(field.fd)
			if !existingValue.Equal(structValue) {
				return false, xerrors.WrapKV(xerrors.E2023(structValue, existingValue), r.CellDebugKV(newPrefix)...)
			}
		} else {
			msg.Set(field.fd, structValue)
		}
	}
	return
}

func (p *tableParser) parseUnionField(field *Field, msg protoreflect.Message, r *book.Row, prefix, cardPrefix string) (present bool, err error) {
	structValue := msg.NewField(field.fd)

	var cell *book.Cell
	newPrefix := joinColumnName(prefix, field.opts.Name)
	if field.opts.Span == tableaupb.Span_SPAN_INNER_CELL {
		// incell union
		if cell, err = r.Cell(newPrefix, p.IsFieldOptional(field)); err != nil {
			return false, err
		}
		present, err = p.parseIncellUnion(field, structValue, cell.Data)
	} else {
		// cross-cell union
		present, err = p.parseUnionMessage(structValue.Message(), field, r, newPrefix, cardPrefix)
	}

	if err != nil {
		return false, xerrors.WrapKV(err, r.CellDebugKV(newPrefix)...)
	}
	if present {
		// Cross-row consistency: each row must produce the same union value.
		if msg.Has(field.fd) {
			existingValue := msg.Get(field.fd)
			if !existingValue.Equal(structValue) {
				return false, xerrors.WrapKV(xerrors.E2023(structValue, existingValue), r.CellDebugKV(newPrefix)...)
			}
		} else {
			msg.Set(field.fd, structValue)
		}
	}
	return
}

func (p *tableParser) parseUnionMessage(msg protoreflect.Message, field *Field, r *book.Row, prefix, cardPrefix string) (present bool, err error) {
	unionDesc := xproto.ExtractUnionDescriptor(msg.Descriptor())
	if unionDesc == nil {
		return false, xerrors.Newf("illegal definition of union: %s", msg.Descriptor().FullName())
	}

	// parse union type
	typeColName := joinColumnName(prefix, strcase.FromContext(p.ctx).ToCamel(unionDesc.TypeName()))
	cell, err := r.Cell(typeColName, p.IsFieldOptional(field))
	if err != nil {
		return false, err
	}

	var typeVal protoreflect.Value
	typeVal, present, err = p.parseFieldValue(unionDesc.Type, cell.Data, nil)
	if err != nil {
		return false, xerrors.WrapKV(err, r.CellDebugKV(typeColName)...)
	}
	if !present {
		return false, nil
	}
	msg.Set(unionDesc.Type, typeVal)

	// parse value
	fieldNumber := int32(typeVal.Enum())
	if fieldNumber == 0 {
		// default enum value 0, no need to parse.
		return false, nil
	}
	valueFD := unionDesc.GetValueByNumber(fieldNumber)
	if valueFD == nil {
		// This enum value has not bound to a oneof field.
		return true, nil
	}
	fieldValue := msg.NewField(valueFD)
	if valueFD.Kind() != protoreflect.MessageKind {
		// just parse field 1 for scalar types.
		valColName := prefix + unionDesc.ValueFieldName() + "1"
		err := func() error {
			cell, err := r.Cell(valColName, false)
			if err != nil {
				return err
			}
			fieldValue, present, err = p.parseFieldValue(valueFD, cell.Data, nil)
			if err != nil {
				return err
			}
			return nil
		}()
		if err != nil {
			return false, xerrors.WrapKV(err, r.CellDebugKV(valColName)...)
		}
	} else {
		// parse all fields for message types.
		md := valueFD.Message()
		fieldMsg := fieldValue.Message()
		for i := 0; i < md.Fields().Len(); i++ {
			fd := md.Fields().Get(i)
			// Use definition order index (i+1) as the column suffix, not the tag number (fd.Number()),
			// so that Field1, Field2, Field3... correspond to fields in definition order.
			valColName := prefix + unionDesc.ValueFieldName() + strconv.Itoa(i+1)
			err := func() error {
				subField := p.parseFieldDescriptor(fd).inheritParentFieldProp(field)
				// incell scalar
				cell, err := r.Cell(valColName, p.IsFieldOptional(subField))
				if err != nil {
					return err
				}
				return p.parseUnionMessageField(subField, fieldMsg, cardPrefix, cell.Data)
			}()
			if err != nil {
				return false, xerrors.WrapKV(err, r.CellDebugKV(valColName)...)
			}
		}
	}
	msg.Set(valueFD, fieldValue)
	return
}

func (p *tableParser) parseScalarField(field *Field, msg protoreflect.Message, r *book.Row, prefix string) (present bool, err error) {
	var newValue protoreflect.Value
	var cell *book.Cell
	colName := joinColumnName(prefix, field.opts.Name)
	if cell, err = r.Cell(colName, p.IsFieldOptional(field)); err != nil {
		return false, err
	}
	newValue, present, err = p.parseFieldValue(field.fd, cell.Data, field.opts.Prop)
	if err != nil {
		return false, xerrors.WrapKV(err, r.CellDebugKV(colName)...)
	}
	if present {
		// Cross-row consistency: each row must produce the same scalar value.
		if msg.Has(field.fd) {
			existingValue := msg.Get(field.fd)
			if !existingValue.Equal(newValue) {
				return false, xerrors.WrapKV(xerrors.E2023(newValue, existingValue), r.CellDebugKV(colName)...)
			}
		} else {
			msg.Set(field.fd, newValue)
		}
	}
	return
}
