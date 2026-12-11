package sqltools

import "encoding/json"

// Input schemas: object schemas with every field required and no others.
var (
	listTablesInput = json.RawMessage(`{
  "type": "object",
  "properties": {},
  "required": [],
  "additionalProperties": false
}`)

	describeTableInput = json.RawMessage(`{
  "type": "object",
  "properties": {
    "table": {"type": "string", "minLength": 1, "description": "Table name, 1 to 255 bytes"}
  },
  "required": ["table"],
  "additionalProperties": false
}`)

	queryInput = json.RawMessage(`{
  "type": "object",
  "properties": {
    "sql": {"type": "string", "minLength": 1, "description": "Exactly one SELECT or .plan SELECT statement, 1 to 65536 bytes; the trailing ; is optional"}
  },
  "required": ["sql"],
  "additionalProperties": false
}`)
)

// Output schemas: each describes the tool's structuredContent.
var (
	listTablesOutput = json.RawMessage(`{
  "type": "object",
  "properties": {
    "tables": {
      "type": "array",
      "items": {
        "type": "object",
        "properties": {
          "name": {"type": "string"},
          "columns": {"type": "array", "items": {"type": "string"}},
          "rows": {"type": "integer"}
        },
        "required": ["name", "columns", "rows"],
        "additionalProperties": false
      }
    }
  },
  "required": ["tables"],
  "additionalProperties": false
}`)

	describeTableOutput = json.RawMessage(`{
  "type": "object",
  "properties": {
    "name": {"type": "string"},
    "columns": {
      "type": "array",
      "items": {
        "type": "object",
        "properties": {
          "name": {"type": "string"},
          "type": {"enum": ["INT", "TEXT", "BOOL"]}
        },
        "required": ["name", "type"],
        "additionalProperties": false
      }
    },
    "indexes": {
      "type": "array",
      "items": {
        "type": "object",
        "properties": {
          "name": {"type": "string"},
          "column": {"type": "string"},
          "method": {"enum": ["hash", "btree"]}
        },
        "required": ["name", "column", "method"],
        "additionalProperties": false
      }
    },
    "rows": {"type": "integer"}
  },
  "required": ["name", "columns", "indexes", "rows"],
  "additionalProperties": false
}`)

	queryOutput = json.RawMessage(`{
  "type": "object",
  "oneOf": [
    {
      "type": "object",
      "properties": {
        "kind": {"const": "rows"},
        "columns": {"type": "array", "items": {"type": "string"}},
        "rows": {
          "type": "array",
          "items": {"type": "array", "items": {"type": ["integer", "string", "boolean", "null"]}}
        },
        "row_count": {"type": "integer"},
        "truncated": {"type": "boolean"}
      },
      "required": ["kind", "columns", "rows", "row_count", "truncated"],
      "additionalProperties": false
    },
    {
      "type": "object",
      "properties": {
        "kind": {"const": "plan"},
        "plan": {"type": "array", "items": {"type": "string"}}
      },
      "required": ["kind", "plan"],
      "additionalProperties": false
    }
  ]
}`)
)
