-- Provide a Windows client on first upgrade and on clean installs.
INSERT INTO client_downloads(id,name,platform,url,subscription_format,enabled,sort_order,created_at_ms,updated_at_ms)
SELECT upper(hex(randomblob(13))), 'v2rayN','Windows','https://github.com/2dust/v2rayN/releases/latest','v2ray',1,
       (SELECT COALESCE(MAX(sort_order),0)+1 FROM client_downloads),
       CAST(unixepoch('subsec')*1000 AS INTEGER), CAST(unixepoch('subsec')*1000 AS INTEGER)
WHERE NOT EXISTS (SELECT 1 FROM client_downloads
                  WHERE lower(name) LIKE '%v2rayn%' AND lower(platform) NOT IN ('android','linux','macos','ios'));
