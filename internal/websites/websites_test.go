package websites

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hcimig/internal/inventory"
)

// tree writes files below a new folder, and leads to them as a web server names them. A
// text that begins with "->" is a link.
func tree(t *testing.T, files map[string]string) Files {
	root := t.TempDir()
	for name, text := range files {
		p := filepath.Join(root, filepath.FromSlash(strings.Replace(name, ":", "", 1)))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return func(p string) string { return filepath.Join(root, filepath.FromSlash(strings.Replace(p, ":", "", 1))) }
}

// said: the sites in short: "https reg.example.ac.th:443", "http :80 at 192.0.2.11".
func said(l []inventory.WebSite) string {
	var out []string
	for _, s := range l {
		x := "http"
		if s.TLS {
			x = "https"
		}
		x = fmt.Sprintf("%s %s:%d", x, s.Name, s.Port)
		if s.Addr != "" {
			x += " at " + s.Addr
		}
		out = append(out, x)
	}
	return strings.Join(out, "\n")
}

func want(t *testing.T, got []inventory.WebSite, lines ...string) {
	t.Helper()
	if g, w := said(got), strings.Join(lines, "\n"); g != w {
		t.Errorf("got\n%s\nwant\n%s", g, w)
	}
}

// debianNginx is the main file as Debian's and Ubuntu's package has it.
const debianNginx = `user www-data;
worker_processes auto;
pid /run/nginx.pid;
include /etc/nginx/modules-enabled/*.conf;

events {
	worker_connections 768;
	# multi_accept on;
}

http {
	##
	# Basic Settings
	##
	sendfile on;
	types_hash_max_size 2048;
	# server_names_hash_bucket_size 64;
	include /etc/nginx/mime.types;
	default_type application/octet-stream;
	ssl_protocols TLSv1 TLSv1.1 TLSv1.2 TLSv1.3; # Dropping SSLv3, ref: POODLE
	access_log /var/log/nginx/access.log;
	gzip on;
	include /etc/nginx/conf.d/*.conf;
	include /etc/nginx/sites-enabled/*;
}

#mail {
#	server {
#		listen     localhost:110;
#	}
#}
`

func TestNginxOfThePackages(t *testing.T) {
	at := tree(t, map[string]string{
		"/etc/nginx/nginx.conf": debianNginx,
		"/etc/nginx/mime.types": "types {\n    text/html html htm shtml;\n}\n",
		"/etc/nginx/sites-enabled/default": `
server {
	listen 80 default_server;
	listen [::]:80 default_server;
	# SSL configuration
	# listen 443 ssl default_server;
	root /var/www/html;
	index index.html index.htm index.nginx-debian.html;
	server_name _;
	location / {
		try_files $uri $uri/ =404;
	}
}`,
	})
	want(t, Nginx("/etc/nginx/nginx.conf", at), "http :80")

	// nginx.org's own package.
	at = tree(t, map[string]string{
		"/etc/nginx/nginx.conf": `
user  nginx;
events { worker_connections  1024; }
http {
    include       /etc/nginx/mime.types;
    log_format  main  '$remote_addr - $remote_user [$time_local] "$request" '
                      '$status $body_bytes_sent "$http_referer" ';
    include /etc/nginx/conf.d/*.conf;
}`,
		"/etc/nginx/conf.d/default.conf": `server {
    listen       80;
    server_name  localhost;
    location / { root /usr/share/nginx/html; }
}`,
	})
	want(t, Nginx("/etc/nginx/nginx.conf", at), "http :80")
}

func TestNginxSites(t *testing.T) {
	at := tree(t, map[string]string{
		"/etc/nginx/nginx.conf": debianNginx,
		"/etc/nginx/conf.d/map.conf": `map $http_upgrade $connection_upgrade { default upgrade; '' close; }
upstream app { server 192.0.2.50:8080; server backup.example.ac.th:8080 backup; }`,
		"/etc/nginx/sites-enabled/reg": `# the office of the registrar
server { listen 80; server_name reg.example.ac.th www.reg.example.ac.th; return 301 https://$host$request_uri; }
server {
	listen 443 ssl http2;
	listen [::]:443 ssl http2;
	listen 443 quic reuseport;
	server_name "reg.example.ac.th" www.reg.example.ac.th;
	include snippets/reg-ssl.conf;
	location ~ "^/[a-z]{2}/" { if ($request_method = POST) { return 405; } proxy_pass http://app; }
	location /lua { content_by_lua_block { ngx.say("}") if x then local t = { server_name = 1 } end } }
	set $x "${host}_a";
}`,
		"/etc/nginx/snippets/reg-ssl.conf": "ssl_certificate /etc/ssl/reg.pem;\n",
		"/etc/nginx/sites-enabled/more": `
server { listen 192.0.2.11:80; server_name exam.example.ac.th; }
server { listen 8080; server_name ~^(?<user>.+)\.example\.ac\.th$ *.lab.example.ac.th .people.example.ac.th; }
server { listen 443; ssl on; server_name old.example.ac.th; }
server { listen 127.0.0.1:8081; server_name status.example.ac.th; }
server { listen unix:/run/x.sock; server_name sock.example.ac.th; }
server { server_name plain.example.ac.th; }
server { listen 80 default_server; server_name _; return 444; }
server { listen 9443 ssl; }`,
		"/etc/nginx/sites-enabled/loop": "include sites-enabled/loop;\n",
	})
	want(t, Nginx("/etc/nginx/nginx.conf", at),
		"http exam.example.ac.th:80 at 192.0.2.11",
		"http people.example.ac.th:8080",
		"https old.example.ac.th:443",
		"http plain.example.ac.th:80",
		"https :9443",
		"http reg.example.ac.th:80",
		"https reg.example.ac.th:443")

	// Streams and mail are no web sites.
	at = tree(t, map[string]string{"/etc/nginx/nginx.conf": `stream { server { listen 443; server_name a.example; } }
mail { server { listen 25; } }`})
	want(t, Nginx("/etc/nginx/nginx.conf", at))
}

func TestApacheOfThePackages(t *testing.T) {
	// Debian and Ubuntu.
	at := tree(t, map[string]string{
		"/etc/apache2/apache2.conf": `# This is the main Apache server configuration file.
DefaultRuntimeDir ${APACHE_RUN_DIR}
PidFile ${APACHE_PID_FILE}
User ${APACHE_RUN_USER}
IncludeOptional mods-enabled/*.load
IncludeOptional mods-enabled/*.conf
# Include list of ports to listen on
Include ports.conf
<Directory />
	Options FollowSymLinks
	AllowOverride None
</Directory>
IncludeOptional conf-enabled/*.conf
IncludeOptional sites-enabled/*.conf
`,
		"/etc/apache2/ports.conf": `Listen 80

<IfModule ssl_module>
	Listen 443
</IfModule>

<IfModule mod_gnutls.c>
	Listen 443
</IfModule>
`,
		"/etc/apache2/sites-enabled/000-default.conf": `<VirtualHost *:80>
	# The ServerName directive sets the request scheme, hostname and port that
	#ServerName www.example.com
	ServerAdmin webmaster@localhost
	DocumentRoot /var/www/html
	ErrorLog ${APACHE_LOG_DIR}/error.log
	CustomLog ${APACHE_LOG_DIR}/access.log combined
</VirtualHost>
`,
	})
	got := Apache("/etc/apache2/apache2.conf", "", at)
	want(t, got, "http :80", "https :443")
	want(t, Served(got, func(p int) bool { return p == 80 }), "http :80") // 443 is not open

	// Red Hat and its relatives.
	at = tree(t, map[string]string{
		"/etc/httpd/conf/httpd.conf": `ServerRoot "/etc/httpd"
Listen 80
Include conf.modules.d/*.conf
User apache
ServerAdmin root@localhost
#ServerName www.example.com:80
DocumentRoot "/var/www/html"
<IfModule mime_magic_module>
    MIMEMagicFile conf/magic
</IfModule>
IncludeOptional conf.d/*.conf
`,
		"/etc/httpd/conf.d/ssl.conf": `Listen 443 https
SSLPassPhraseDialog exec:/usr/libexec/httpd-ssl-pass-dialog
<VirtualHost _default_:443>
#ServerName www.example.com:443
ErrorLog logs/ssl_error_log
SSLEngine on
SSLCertificateFile /etc/pki/tls/certs/localhost.crt
BrowserMatch "MSIE [2-5]" \
         nokeepalive ssl-unclean-shutdown \
         downgrade-1.0 force-response-1.0
</VirtualHost>
`,
	})
	want(t, Apache("/etc/httpd/conf/httpd.conf", "", at), "https :443", "http :80")
}

func TestApacheSites(t *testing.T) {
	at := tree(t, map[string]string{
		"/etc/httpd/conf/httpd.conf": "ServerRoot /etc/httpd\r\nDefine FACULTY science.example.ac.th\r\nListen 80\r\nListen 192.0.2.11:8080\r\nListen 443 https\r\nInclude conf.d/\r\nInclude ${UNKNOWN}/x.conf\r\n",
		"/etc/httpd/conf.d/a.conf": `<VirtualHost *:80 *:443>
  ServerAlias www.arts.example.ac.th old-arts.example.ac.th
  ServerName https://arts.example.ac.th:443
</VirtualHost>
<virtualhost 192.0.2.11:80>
  servername "exam.example.ac.th"
</virtualhost>
<VirtualHost *>
  ServerName ${FACULTY}
</VirtualHost>
<VirtualHost *:80>
  ServerAlias *.students.example.ac.th
</VirtualHost>
<Macro Site $name>
<VirtualHost *:80>
  ServerName $name.example.ac.th
</VirtualHost>
</Macro>
Use Site one
`,
		"/etc/httpd/conf.d/more/b.conf": "<VirtualHost 127.0.0.1:80>\nServerName inside.example.ac.th\n</VirtualHost>\n<VirtualHost *:8443>\nServerName pay.example.ac.th\nInclude snippets/ssl.inc\n</VirtualHost>\n",
		"/etc/httpd/snippets/ssl.inc":   "SSLEngine on\n",
	})
	want(t, Served(Apache("/etc/httpd/conf/httpd.conf", "", at), func(int) bool { return true }),
		"https arts.example.ac.th:443",
		"https science.example.ac.th:443",
		"http arts.example.ac.th:80",
		"http exam.example.ac.th:80 at 192.0.2.11",
		"http science.example.ac.th:80",
		"http science.example.ac.th:8080 at 192.0.2.11",
		"https pay.example.ac.th:8443")
}

func TestApacheOnWindows(t *testing.T) {
	files, root := ApacheMain("", `C:\AppServ\Apache24\bin\httpd.exe`)
	if root != "" || files[0] != "C:/AppServ/Apache24/conf/httpd.conf" {
		t.Fatalf("%q %q", files, root)
	}
	at := tree(t, map[string]string{
		"C:/AppServ/Apache24/conf/httpd.conf": `Define SRVROOT "C:/AppServ/Apache24"
ServerRoot "${SRVROOT}"
Listen 80
<IfModule ssl_module>
Listen 443
</IfModule>
ServerName localhost:80
Include conf/extra/httpd-vhosts.conf
`,
		"C:/AppServ/Apache24/conf/extra/httpd-vhosts.conf": `<VirtualHost *:80>
    DocumentRoot "C:\AppServ\www\library"
    ServerName library.example.ac.th
</VirtualHost>
`,
	})
	want(t, Served(Apache(files[0], root, at), func(p int) bool { return p == 80 }), "http library.example.ac.th:80")
}

func TestIIS(t *testing.T) {
	config := "\ufeff" + `<?xml version="1.0" encoding="UTF-8"?>
<configuration>
    <configSections>
        <sectionGroup name="system.applicationHost">
            <section name="sites" allowDefinition="AppHostOnly" overrideModeDefault="Deny" />
        </sectionGroup>
    </configSections>
    <system.applicationHost>
        <applicationPools>
            <add name="DefaultAppPool" />
        </applicationPools>
        <sites>
            <site name="Default Web Site" id="1" serverAutoStart="false">
                <application path="/"><virtualDirectory path="/" physicalPath="%SystemDrive%\inetpub\wwwroot" /></application>
                <bindings>
                    <binding protocol="http" bindingInformation="*:80:" />
                </bindings>
            </site>
            <site name="reg" id="2">
                <bindings>
                    <binding protocol="http" bindingInformation="*:80:Reg.example.ac.th" />
                    <binding protocol="https" bindingInformation="192.0.2.11:443:reg.example.ac.th" sslFlags="1" />
                    <binding protocol="net.tcp" bindingInformation="808:*" />
                </bindings>
            </site>
            <site name="update" id="3">
                <bindings><binding protocol="http" bindingInformation="[::]:8530:" /></bindings>
            </site>
            <siteDefaults><logFile logFormat="W3C" /></siteDefaults>
        </sites>
    </system.applicationHost>
</configuration>`
	want(t, IIS([]byte(config)), "http reg.example.ac.th:80", "https reg.example.ac.th:443 at 192.0.2.11", "http :8530")
	want(t, IIS([]byte("no settings")))
	if !IISElsewhere([]byte(`<configuration><configSections/><configurationRedirection enabled="true" path="\\files\iis" userName="x" /></configuration>`)) ||
		IISElsewhere([]byte(`<configuration><configurationRedirection /></configuration>`)) {
		t.Error("where the settings are kept was read wrongly")
	}
}

// The files are found from what runs: its command line, or where its program is.
func TestWhereTheSettingsBegin(t *testing.T) {
	for _, c := range []struct{ cmdline, program, first string }{
		{"nginx: master process /usr/sbin/nginx -g daemon on; master_process on;", "/usr/sbin/nginx", "/usr/conf/nginx.conf"},
		{"nginx: master process /usr/sbin/nginx -c /etc/nginx/nginx.conf\x00", "/usr/sbin/nginx", "/etc/nginx/nginx.conf"},
		{"nginx: master process /opt/gitlab/embedded/sbin/nginx -p /var/opt/gitlab/nginx", "/opt/gitlab/embedded/sbin/nginx", "/var/opt/gitlab/nginx/conf/nginx.conf"},
		{"nginx: master process nginx -p /srv/web -c web.conf", "/usr/local/nginx/sbin/nginx", "/srv/web/web.conf"},
		{"nginx\x00-g\x00daemon off;\x00", "/usr/local/nginx/sbin/nginx", "/usr/local/nginx/conf/nginx.conf"},
		{"nginx: worker process", "/usr/sbin/nginx", ""},
		{"", `C:\nginx\nginx.exe`, "C:/nginx/conf/nginx.conf"},
	} {
		first := ""
		if l := NginxMain(c.cmdline, c.program); len(l) > 0 {
			first = l[0]
		}
		if first != c.first {
			t.Errorf("%q: %q, want %q", c.cmdline, first, c.first)
		}
	}
	for _, c := range []struct{ cmdline, program, first, root string }{
		{"/usr/sbin/httpd\x00-DFOREGROUND\x00", "/usr/sbin/httpd", "/usr/conf/httpd.conf", ""},
		{"/usr/sbin/httpd2-prefork\x00-DSYSCONFIG\x00-C\x00PidFile /run/httpd.pid\x00-f\x00/etc/apache2/httpd.conf\x00", "/usr/sbin/httpd2-prefork", "/etc/apache2/httpd.conf", ""},
		{"/opt/lampp/bin/httpd\x00-k\x00start\x00", "/opt/lampp/bin/httpd", "/opt/lampp/conf/httpd.conf", ""},
		{"httpd\x00-d\x00/srv/www\x00-f\x00conf/my.conf\x00", "/usr/sbin/httpd", "/srv/www/conf/my.conf", "/srv/www"},
	} {
		l, root := ApacheMain(c.cmdline, c.program)
		if l[0] != c.first || root != c.root {
			t.Errorf("%q: %q %q, want %q %q", c.cmdline, l[0], root, c.first, c.root)
		}
	}
}

func TestServedKeepsOrderAndLimit(t *testing.T) {
	var all []inventory.WebSite
	for i := 0; i < mostSites+20; i++ {
		all = append(all, inventory.WebSite{Name: fmt.Sprintf("s%d.example.ac.th", i), Port: 80})
	}
	if got := Served(all, func(int) bool { return true }); len(got) != mostSites || got[0].Name != "s0.example.ac.th" {
		t.Fatalf("%d sites, the first %v", len(got), got[0])
	}
}
