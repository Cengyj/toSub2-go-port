import React from "react";

export function Sub2ApiGroupPicker({groups, selected, loaded = false, onToggle, onChange}) {
  const selectedIds = new Set(selected.map(String));
  const available = new Map(groups.map(group => [String(group.id), group]));
  const unlisted = [...selectedIds].filter(id => !available.has(id));
  const rows = [...available.values(), ...unlisted.map(id => ({id, unlisted: true}))];
  return <fieldset className="settings-field wide-settings-field sub2api-group-field">
    <legend>目标号池（可多选）</legend>
    <section className="sub2api-group-picker" aria-label="目标号池">
      {rows.map(group => {
        const id = String(group.id);
        return <label key={id} className="sub2api-group-option" data-unlisted={group.unlisted || undefined}>
          <input type="checkbox" aria-label={"号池 #" + id} checked={selectedIds.has(id)}
            onChange={event => onToggle(id, event.target.checked)}/>
          <span>{group.unlisted ? "号池 #" + id : group.name}
            {group.unlisted && <small>{loaded ? "当前列表未返回" : "名称待读取"}</small>}
          </span>
          <small>ID: {id}</small>
        </label>;
      })}
      {!rows.length && <div className="sub2api-group-empty">{loaded ? "当前密钥没有返回可选的号池" : "读取配置后可选择授权范围内的号池"}</div>}
    </section>
    <section className="sub2api-group-selection" aria-label="号池选择操作">
      <span>已选 {selectedIds.size} 个{loaded && unlisted.length > 0 && " · " + unlisted.length + " 个未在列表中"}</span>
      <button type="button" disabled={!available.size || [...available.keys()].every(id => selectedIds.has(id))}
        onClick={() => onChange([...new Set([...selectedIds, ...available.keys()])])}>全选</button>
      <button type="button" disabled={!selectedIds.size} onClick={() => onChange([])}>清空</button>
    </section>
    {loaded && unlisted.length > 0 && <p className="sub2api-group-unlisted-note">
      保存仍会包含未返回的已选号池。如需移除，请取消对应勾选后保存。
    </p>}
  </fieldset>;
}
