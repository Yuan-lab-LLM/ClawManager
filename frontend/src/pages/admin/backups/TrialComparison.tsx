export type Comparison = {
  format: string; source_image?: string; target_image?: string;
  source_storage?: string; target_storage?: string; target_rows?: Record<string, number>;
};

const fields = [
  ['users', '用户', 'Users'], ['instances', '实例', 'Instances'], ['teams', '团队', 'Teams'],
  ['llm_models', '模型', 'Models'], ['skills', '技能', 'Skills'], ['user_quotas', '配额', 'Quotas'],
  ['openclaw_config_bundles', '配置包', 'Configuration bundles'], ['system_image_settings', '镜像设置', 'Image settings'],
  ['enterprise_auth_settings', '企业登录设置', 'Sign-in settings'], ['northbound_admin_settings', '北向接口设置', 'API settings'],
  ['routing_classifier_settings', '路由设置', 'Routing settings'], ['openclaw_config_resources', '配置资源', 'Configuration resources'],
];

export default function TrialComparison({ value, counts, zh }: {
  value: Comparison; counts: Record<string, number>; zh: boolean;
}) {
  const unknown = zh ? '未知' : 'Unknown';
  const image = (s?: string) => s?.split('@sha256:').pop()?.slice(0, 12);
  const rows = [
    [zh ? 'CM 镜像' : 'CM image', value.source_image, value.target_image],
    [zh ? '工作区存储类' : 'Workspace storage class', value.source_storage, value.target_storage],
    ...fields.filter(([key]) => key in counts).map(([key, cn, en]) => [zh ? cn : en, counts[key], value.target_rows?.[key]]),
  ];
  return <section className="min-w-0 space-y-2" aria-label={zh ? '恢复差异' : 'Restore comparison'}>
    <p className="break-all">{zh ? '备份格式' : 'Backup format'} {value.format}</p>
    <div className="overflow-x-auto">
      <table className="w-full whitespace-nowrap text-left">
        <thead><tr>{(zh ? ['项目', '备份', '目标当前值', '对比'] : ['Item', 'Backup', 'Current target', 'Comparison'])
          .map(title => <th key={title} className="px-2 py-1">{title}</th>)}</tr></thead>
        <tbody>{rows.map(([title, a, b], index) => <tr key={title} className="border-t border-[var(--cm-border-subtle)]">
          <th scope="row" className="px-2 py-1 font-normal">{title}</th>
          {[a, b].map((cell, i) => <td key={i} className="px-2 py-1" title={cell?.toString()}>
            {index === 0 ? image(cell?.toString()) ?? unknown : cell ?? unknown}</td>)}
          <td className="px-2 py-1">{a == null || b == null ? unknown : a === b
            ? (zh ? '相同' : 'Same') : (zh ? '不同' : 'Different')}</td>
        </tr>)}</tbody>
      </table>
    </div>
    <p>{zh ? '目标数量含初始数据。数量相同不代表内容一致。' : 'Target totals include initial data. Equal counts do not establish content equality.'}</p>
  </section>;
}
