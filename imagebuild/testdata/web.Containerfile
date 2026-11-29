# Written by accrete for the image web (recipe 93ea310ac37e). Edit the recipe, not this.
FROM registry.access.redhat.com/ubi9/ubi:9.6
LABEL io.accretion.recipe="93ea310ac37e7bb5815c40bee39d07704be693937f5417bd1d0965a6b05ef944"
LABEL org.opencontainers.image.description="nginx on UBI"
LABEL org.opencontainers.image.title="web"
LABEL team="ops"
ENV APP_ENV="lab"
RUN set -e; if command -v dnf >/dev/null 2>&1; then dnf -y install nginx && dnf clean all; elif command -v microdnf >/dev/null 2>&1; then microdnf -y install nginx && microdnf clean all; elif command -v apt-get >/dev/null 2>&1; then apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends nginx && rm -rf /var/lib/apt/lists/*; elif command -v apk >/dev/null 2>&1; then apk add --no-cache nginx; else echo 'accrete: the base image has no dnf, microdnf, apt-get or apk to install packages with' >&2; exit 1; fi
COPY ["files/0","/etc/nginx/conf.d/app.conf"]
RUN chmod 0644 '/etc/nginx/conf.d/app.conf'
WORKDIR /srv
RUN nginx -t
USER nginx
EXPOSE 8080
CMD ["nginx","-g","daemon off;"]
