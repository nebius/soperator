# syntax=docker.io/docker/dockerfile-upstream:1.20.0

ARG SLURM_BASE_IMAGE

FROM ${SLURM_BASE_IMAGE} AS slurmrestd

# Expose the port used for accessing slurmrestd
EXPOSE 6820

# Copy & run the entrypoint script
COPY images/restd/slurmrestd_entrypoint.sh /opt/bin/slurm/
RUN chmod +x /opt/bin/slurm/slurmrestd_entrypoint.sh
ENTRYPOINT ["/opt/bin/slurm/slurmrestd_entrypoint.sh"]
