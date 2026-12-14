// Package ptp defines Picture Transfer Protocol (ISO 15740) codes and the
// dataset encodings used on the wire. It is transport independent.
package ptp

import "fmt"

// OpCode is a PTP operation code.
type OpCode uint16

// Standard operations. Only read-only operations are listed on purpose: this
// project never deletes, formats or modifies media on the camera.
const (
	OpGetDeviceInfo      OpCode = 0x1001
	OpOpenSession        OpCode = 0x1002
	OpCloseSession       OpCode = 0x1003
	OpGetStorageIDs      OpCode = 0x1004
	OpGetStorageInfo     OpCode = 0x1005
	OpGetNumObjects      OpCode = 0x1006
	OpGetObjectHandles   OpCode = 0x1007
	OpGetObjectInfo      OpCode = 0x1008
	OpGetObject          OpCode = 0x1009
	OpGetThumb           OpCode = 0x100A
	OpGetDevicePropDesc  OpCode = 0x1014
	OpGetDevicePropValue OpCode = 0x1015
	OpGetPartialObject   OpCode = 0x101B
)

var opNames = map[OpCode]string{
	OpGetDeviceInfo:      "GetDeviceInfo",
	OpOpenSession:        "OpenSession",
	OpCloseSession:       "CloseSession",
	OpGetStorageIDs:      "GetStorageIDs",
	OpGetStorageInfo:     "GetStorageInfo",
	OpGetNumObjects:      "GetNumObjects",
	OpGetObjectHandles:   "GetObjectHandles",
	OpGetObjectInfo:      "GetObjectInfo",
	OpGetObject:          "GetObject",
	OpGetThumb:           "GetThumb",
	OpGetDevicePropDesc:  "GetDevicePropDesc",
	OpGetDevicePropValue: "GetDevicePropValue",
	OpGetPartialObject:   "GetPartialObject",
}

// RegisterOpName lets vendor packages give their operations readable names.
func RegisterOpName(op OpCode, name string) { opNames[op] = name }

func (c OpCode) String() string {
	if n, ok := opNames[c]; ok {
		return n
	}
	return fmt.Sprintf("Op(0x%04X)", uint16(c))
}

// RespCode is a PTP response code.
type RespCode uint16

const (
	RespOK                    RespCode = 0x2001
	RespGeneralError          RespCode = 0x2002
	RespSessionNotOpen        RespCode = 0x2003
	RespInvalidTransactionID  RespCode = 0x2004
	RespOperationNotSupported RespCode = 0x2005
	RespParameterNotSupported RespCode = 0x2006
	RespIncompleteTransfer    RespCode = 0x2007
	RespInvalidStorageID      RespCode = 0x2008
	RespInvalidObjectHandle   RespCode = 0x2009
	RespStoreNotAvailable     RespCode = 0x2013
	RespDeviceBusy            RespCode = 0x2019
	RespAccessDenied          RespCode = 0x200F
	RespInvalidParameter      RespCode = 0x201D
	RespSessionAlreadyOpen    RespCode = 0x201E
	RespTransactionCancelled  RespCode = 0x201F
)

var respNames = map[RespCode]string{
	RespOK:                    "OK",
	RespGeneralError:          "GeneralError",
	RespSessionNotOpen:        "SessionNotOpen",
	RespInvalidTransactionID:  "InvalidTransactionID",
	RespOperationNotSupported: "OperationNotSupported",
	RespParameterNotSupported: "ParameterNotSupported",
	RespIncompleteTransfer:    "IncompleteTransfer",
	RespInvalidStorageID:      "InvalidStorageID",
	RespInvalidObjectHandle:   "InvalidObjectHandle",
	RespStoreNotAvailable:     "StoreNotAvailable",
	RespDeviceBusy:            "DeviceBusy",
	RespAccessDenied:          "AccessDenied",
	RespInvalidParameter:      "InvalidParameter",
	RespSessionAlreadyOpen:    "SessionAlreadyOpen",
	RespTransactionCancelled:  "TransactionCancelled",
}

func (c RespCode) String() string {
	if n, ok := respNames[c]; ok {
		return n
	}
	return fmt.Sprintf("Resp(0x%04X)", uint16(c))
}

// Error is returned when the responder completes an operation with a code
// other than OK.
type Error struct {
	Op   OpCode
	Code RespCode
}

func (e *Error) Error() string { return fmt.Sprintf("%v: %v", e.Op, e.Code) }

// EventCode is a PTP event code.
type EventCode uint16

func (c EventCode) String() string {
	switch c {
	case 0x4002:
		return "ObjectAdded"
	case 0x4003:
		return "ObjectRemoved"
	case 0x4004:
		return "StoreAdded"
	case 0x4005:
		return "StoreRemoved"
	case 0x4006:
		return "DevicePropChanged"
	case 0x4008:
		return "DeviceInfoChanged"
	case 0x400A:
		return "StoreFull"
	case 0x400C:
		return "StorageInfoChanged"
	case 0x400D:
		return "CaptureComplete"
	}
	return fmt.Sprintf("Event(0x%04X)", uint16(c))
}

// ObjectFormat is a PTP object format code.
type ObjectFormat uint16

const (
	FormatAssociation ObjectFormat = 0x3001 // folder
	FormatEXIFJPEG    ObjectFormat = 0x3801
	FormatTIFF        ObjectFormat = 0x3804
	FormatUndefined   ObjectFormat = 0x3000
	FormatMOV         ObjectFormat = 0x300D
)

func (f ObjectFormat) String() string {
	switch f {
	case FormatAssociation:
		return "Folder"
	case FormatEXIFJPEG:
		return "JPEG"
	case FormatTIFF:
		return "TIFF"
	case FormatUndefined:
		return "Undefined"
	case FormatMOV:
		return "MOV"
	}
	return fmt.Sprintf("Format(0x%04X)", uint16(f))
}
