package schemaops

import (
	"fmt"
	"strings"

	"github.com/herubber/dbstudio/internal/catalog"
)

// ERColumn 供 ER 图表卡片渲染的精简列节点
type ERColumn struct {
	Name          string `json:"name"`
	DataType      string `json:"data_type"`
	Nullable      bool   `json:"nullable"`
	IsPrimaryKey  bool   `json:"is_primary_key"`
	IsForeignKey  bool   `json:"is_foreign_key"`
	Comment       string `json:"comment,omitempty"`
}

// ERNode ER 图中的一张表实体节点
type ERNode struct {
	ID      string     `json:"id"`
	Schema  string     `json:"schema,omitempty"`
	Table   string     `json:"table"`
	Comment string     `json:"comment,omitempty"`
	Columns []ERColumn `json:"columns" nullable:"false"`
}

// EREdge ER 图中的一条外键有向关系边（source 子表 → target 主表）
type EREdge struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	SourceNodeID string `json:"source_node_id"`
	SourceColumn string `json:"source_column"`
	TargetNodeID string `json:"target_node_id"`
	TargetColumn string `json:"target_column"`
	OnDelete     string `json:"on_delete,omitempty"`
	OnUpdate     string `json:"on_update,omitempty"`
}

// ERDiagram 完整离线 ER 关系图数据包
type ERDiagram struct {
	Database string   `json:"database,omitempty"`
	Schema   string   `json:"schema,omitempty"`
	Nodes    []ERNode `json:"nodes" nullable:"false"`
	Edges    []EREdge `json:"edges" nullable:"false"`
}

// BuildERDiagram 从批量自省出的权威 TableSchema 列表构建 ER 节点与外键关系边
func BuildERDiagram(database, schema string, tables []catalog.TableSchema) ERDiagram {
	nodeIDByKey := make(map[string]string, len(tables)*2)
	nodes := make([]ERNode, 0, len(tables))

	for _, ts := range tables {
		nid := makeNodeID(ts.Schema, ts.Name)
		nodeIDByKey[strings.ToLower(ts.Name)] = nid
		if ts.Schema != "" {
			nodeIDByKey[strings.ToLower(ts.Schema+"."+ts.Name)] = nid
		}

		fkColSet := make(map[string]bool)
		for _, fk := range ts.ForeignKeys {
			for _, col := range fk.Columns {
				fkColSet[strings.ToLower(col)] = true
			}
		}

		cols := make([]ERColumn, 0, len(ts.Columns))
		for _, c := range ts.Columns {
			cols = append(cols, ERColumn{
				Name:         c.Name,
				DataType:     c.DataType,
				Nullable:     c.Nullable,
				IsPrimaryKey: c.IsPrimaryKey,
				IsForeignKey: fkColSet[strings.ToLower(c.Name)],
				Comment:      c.Comment,
			})
		}

		nodes = append(nodes, ERNode{
			ID:      nid,
			Schema:  ts.Schema,
			Table:   ts.Name,
			Comment: ts.Comment,
			Columns: cols,
		})
	}

	edges := make([]EREdge, 0)
	edgeSeq := 0
	for _, ts := range tables {
		srcID := makeNodeID(ts.Schema, ts.Name)
		for _, fk := range ts.ForeignKeys {
			targetKey := strings.ToLower(fk.RefTable)
			if fk.RefSchema != "" {
				if id, ok := nodeIDByKey[strings.ToLower(fk.RefSchema+"."+fk.RefTable)]; ok {
					targetKey = strings.ToLower(fk.RefSchema + "." + fk.RefTable)
					_ = id
				}
			}
			tgtID, ok := nodeIDByKey[targetKey]
			if !ok {
				tgtID, ok = nodeIDByKey[strings.ToLower(fk.RefTable)]
			}
			if !ok {
				continue
			}
			srcCol := ""
			if len(fk.Columns) > 0 {
				srcCol = strings.Join(fk.Columns, ",")
			}
			tgtCol := ""
			if len(fk.RefColumns) > 0 {
				tgtCol = strings.Join(fk.RefColumns, ",")
			}
			edgeSeq++
			edges = append(edges, EREdge{
				ID:           fmt.Sprintf("fk-%d-%s-%s", edgeSeq, srcID, tgtID),
				Name:         fk.Name,
				SourceNodeID: srcID,
				SourceColumn: srcCol,
				TargetNodeID: tgtID,
				TargetColumn: tgtCol,
				OnDelete:     fk.OnDelete,
				OnUpdate:     fk.OnUpdate,
			})
		}
	}

	return ERDiagram{
		Database: database,
		Schema:   schema,
		Nodes:    nodes,
		Edges:    edges,
	}
}

func makeNodeID(schema, table string) string {
	if schema != "" {
		return schema + "." + table
	}
	return table
}
