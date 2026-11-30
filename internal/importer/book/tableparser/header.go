package tableparser

import (
	"github.com/tableauio/tableau/options"
	"github.com/tableauio/tableau/proto/tableaupb"
)

// Header represents the table sheet header options. It merges sheet-level,
// book-level, and global-level header options into the final header options.
type Header struct {
	NameRow  int
	TypeRow  int
	NoteRow  int
	DataRow  int
	NameLine int
	TypeLine int
	NoteLine int
	Sep      string
	Subsep   string

	AdjacentKey bool
}

// NewHeader creates a new header, which merges sheet-level, book-level, and
// global-level header options into the final header options.
func NewHeader(sheetOpts *tableaupb.WorksheetOptions, bookOpts *tableaupb.WorkbookOptions, globalOpts *tableaupb.ConfgenOptions) *Header {
	hdr := &Header{}
	// name row
	if sheetOpts.GetNamerow() != 0 {
		hdr.NameRow = int(sheetOpts.GetNamerow())
	} else if bookOpts.GetNamerow() != 0 {
		hdr.NameRow = int(bookOpts.GetNamerow())
	} else if globalOpts.GetNamerow() != 0 {
		hdr.NameRow = int(globalOpts.GetNamerow())
	} else {
		hdr.NameRow = options.DefaultNameRow
	}
	// type row
	if sheetOpts.GetTyperow() != 0 {
		hdr.TypeRow = int(sheetOpts.GetTyperow())
	} else if bookOpts.GetTyperow() != 0 {
		hdr.TypeRow = int(bookOpts.GetTyperow())
	} else if globalOpts.GetTyperow() != 0 {
		hdr.TypeRow = int(globalOpts.GetTyperow())
	} else {
		hdr.TypeRow = options.DefaultTypeRow
	}
	// note row
	if sheetOpts.GetNoterow() != 0 {
		hdr.NoteRow = int(sheetOpts.GetNoterow())
	} else if bookOpts.GetNoterow() != 0 {
		hdr.NoteRow = int(bookOpts.GetNoterow())
	} else if globalOpts.GetNoterow() != 0 {
		hdr.NoteRow = int(globalOpts.GetNoterow())
	} else {
		hdr.NoteRow = options.DefaultNoteRow
	}
	// data row
	if sheetOpts.GetDatarow() != 0 {
		hdr.DataRow = int(sheetOpts.GetDatarow())
	} else if bookOpts.GetDatarow() != 0 {
		hdr.DataRow = int(bookOpts.GetDatarow())
	} else if globalOpts.GetDatarow() != 0 {
		hdr.DataRow = int(globalOpts.GetDatarow())
	} else {
		hdr.DataRow = options.DefaultDataRow
	}
	// name line
	if sheetOpts.GetNameline() != 0 {
		hdr.NameLine = int(sheetOpts.GetNameline())
	} else if bookOpts.GetNameline() != 0 {
		hdr.NameLine = int(bookOpts.GetNameline())
	} else if globalOpts.GetNameline() != 0 {
		hdr.NameLine = int(globalOpts.GetNameline())
	} else {
		hdr.NameLine = 0
	}
	// type line
	if sheetOpts.GetTypeline() != 0 {
		hdr.TypeLine = int(sheetOpts.GetTypeline())
	} else if bookOpts.GetTypeline() != 0 {
		hdr.TypeLine = int(bookOpts.GetTypeline())
	} else if globalOpts.GetTypeline() != 0 {
		hdr.TypeLine = int(globalOpts.GetTypeline())
	} else {
		hdr.TypeLine = 0
	}
	// note line
	if sheetOpts.GetNoteline() != 0 {
		hdr.NoteLine = int(sheetOpts.GetNoteline())
	} else if bookOpts.GetNoteline() != 0 {
		hdr.NoteLine = int(bookOpts.GetNoteline())
	} else if globalOpts.GetNoteline() != 0 {
		hdr.NoteLine = int(globalOpts.GetNoteline())
	} else {
		hdr.NoteLine = 0
	}
	// sep
	if sheetOpts.GetSep() != "" {
		hdr.Sep = sheetOpts.GetSep()
	} else if bookOpts.GetSep() != "" {
		hdr.Sep = bookOpts.GetSep()
	} else if globalOpts.GetSep() != "" {
		hdr.Sep = globalOpts.GetSep()
	} else {
		hdr.Sep = options.DefaultSep
	}
	// subsep
	if sheetOpts.GetSubsep() != "" {
		hdr.Subsep = sheetOpts.GetSubsep()
	} else if bookOpts.GetSubsep() != "" {
		hdr.Subsep = bookOpts.GetSubsep()
	} else if globalOpts.GetSubsep() != "" {
		hdr.Subsep = globalOpts.GetSubsep()
	} else {
		hdr.Subsep = options.DefaultSubsep
	}

	// AjacentKey
	hdr.AdjacentKey = sheetOpts.GetAdjacentKey()

	return hdr
}
