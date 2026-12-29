FROM docker.io/library/python@sha256:b47659d21a60135f52f162f9a9234784dcef99bdbaf6cd57c8486bfd0eddb29d
COPY . /opt/
COPY lib/ld-linux-x86-64.so.2 /lib64/ld-linux-x86-64.so.2
ENV ROOT=/opt GDAL_DATA=/opt/gdal PROJ_DATA=/opt/proj GDAL_CACHEMAX=64 GDAL_NUM_THREADS=1 RAYON_NUM_THREADS=1
WORKDIR /opt
RUN sha256sum -c SHA256SUMS >/dev/null
USER 65532:65532
